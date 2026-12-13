package cli

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VersionLock/versionlock/internal/contracttest"
)

var token = "vls_" + strings.Repeat("A", 43)

func init() {
	pollEvery = 10 * time.Millisecond
}

// fakeAPI answers POST with the accepted fixture, then GET with queued
// polls times, then with final.
type fakeAPI struct {
	t       *testing.T
	srv     *httptest.Server
	final   []byte
	queued  int
	refuse  int // answer POST with this status
	mu      sync.Mutex
	bodies  []map[string]any
	gets    int
	headers http.Header
}

func newAPI(t *testing.T, final string, queued int) *fakeAPI {
	f := &fakeAPI{t: t, queued: queued}
	if final != "" {
		f.final = contracttest.Read(t, final)
	}
	accepted := contracttest.Read(t, "snapshot-accepted.v1.json")
	pending := contracttest.Read(t, "snapshot-status-queued.v1.json")
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/snapshots":
			f.headers = r.Header.Clone()
			if f.refuse != 0 {
				w.WriteHeader(f.refuse)
				w.Write([]byte(`{"error":{"code":"unauthorized","message":"The token is not valid."}}`))
				return
			}
			zr, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			var body map[string]any
			if err := json.NewDecoder(zr).Decode(&body); err != nil {
				t.Error(err)
			}
			f.bodies = append(f.bodies, body)
			w.WriteHeader(http.StatusAccepted)
			w.Write(accepted)
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/snapshots/5b0f8d3e-6a7c-4c1e-9f2a-0d4b8e7c6a51":
			f.gets++
			if f.gets <= f.queued || f.final == nil {
				w.Write(pending)
				return
			}
			w.Write(f.final)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

type run struct {
	code           int
	stdout, stderr string
}

func (f *fakeAPI) run(t *testing.T, root string, env map[string]string, args ...string) run {
	t.Helper()
	full := append([]string{"push", "--root", root}, args...)
	if f != nil {
		full = append([]string{"push", "--root", root, "--url", f.srv.URL + "/api/v1"}, args...)
	}
	var out, errOut bytes.Buffer
	code := Run(context.Background(), full, func(k string) string { return env[k] }, &out, &errOut)
	return run{code, out.String(), errOut.String()}
}

func project(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for p, c := range map[string]string{
		"composer.lock":                    `{"packages": []}`,
		"web/themes/site/yarn.lock":        "# yarn lockfile v1\n",
		"web/themes/site/package.json":     "{}",
		"docs/notes.txt":                   "not a lockfile",
		"node_modules/x/package-lock.json": "{}",
	} {
		full := filepath.Join(root, filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte(c), 0o644)
	}
	return root
}

var withToken = map[string]string{"VERSIONLOCK_TOKEN": token}

func TestPushSendsTheSnapshotTheContractDescribes(t *testing.T) {
	api := newAPI(t, "snapshot-status-done.v1.json", 2)
	r := api.run(t, project(t), withToken, "-r", "--runtime", "php=8.3.14", "--runtime", "mariadb=11.4.4", "--platform", "drupal=11.2.5")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	if len(api.bodies) != 1 {
		t.Fatalf("%d posts", len(api.bodies))
	}
	body := api.bodies[0]

	// The same keys as the contract's request.
	var fx map[string]any
	contracttest.Decode(t, "snapshot-request.v1.json", &fx)
	var want, got []string
	for k := range fx {
		want = append(want, k)
	}
	for k := range body {
		got = append(got, k)
	}
	slices.Sort(want)
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("keys %v, the contract's %v", got, want)
	}

	if body["contract"] != 1.0 || body["scope"] != "deployed" {
		t.Errorf("contract %v scope %v", body["contract"], body["scope"])
	}
	if c := body["collector"].(map[string]any); c["name"] != "versionlock-cli" || c["version"] == "" {
		t.Errorf("collector %v", c)
	}
	if _, err := time.Parse(time.RFC3339, body["collected_at"].(string)); err != nil {
		t.Error(err)
	}
	var paths []string
	for _, f := range body["files"].([]any) {
		paths = append(paths, f.(map[string]any)["path"].(string))
	}
	if !slices.Equal(paths, []string{"composer.lock", "web/themes/site/yarn.lock"}) {
		t.Errorf("files %v", paths)
	}
	if f := body["files"].([]any)[0].(map[string]any); f["content"] != `{"packages": []}` {
		t.Errorf("content %v", f["content"])
	}
	rt, _ := json.Marshal(body["runtime"])
	if string(rt) != `[{"product":"php","version":"8.3.14"},{"product":"mariadb","version":"11.4.4"}]` {
		t.Errorf("runtime %s", rt)
	}
	if p := body["platform"].(map[string]any); p["product"] != "drupal" || p["version"] != "11.2.5" {
		t.Errorf("platform %v", p)
	}
	if ua := api.headers.Get("User-Agent"); !strings.HasPrefix(ua, "versionlock-cli/") {
		t.Errorf("User-Agent %q", ua)
	}
	if api.gets != 3 {
		t.Errorf("polled %d times", api.gets)
	}
	for _, want := range []string{
		"sending 2 files",
		"done: 5 packages",
		"composer.lock: 4 packages (php/composerlock)",
		"web/README.txt: not parsed (no_parser)",
		"open findings: 0 critical, 1 high, 2 medium, 0 low, 0 unknown",
		"DRUPAL-CONTRIB-2026-012  drupal/webform 6.2.0, fixed in 6.2.10",
		"and 2 more",
	} {
		if !strings.Contains(r.stderr, want) {
			t.Errorf("output lacks %q:\n%s", want, r.stderr)
		}
	}
	if strings.Contains(r.stderr, token) || strings.Contains(r.stdout, token) {
		t.Error("the token was printed")
	}
}

func TestFailOnSetsTheExitCode(t *testing.T) {
	// The done fixture has 1 high and 2 medium findings.
	for failOn, want := range map[string]int{
		"none": ExitOK, "critical": ExitOK, "high": ExitFindings, "medium": ExitFindings, "any": ExitFindings,
	} {
		api := newAPI(t, "snapshot-status-done.v1.json", 0)
		r := api.run(t, project(t), withToken, "--fail-on", failOn)
		if r.code != want {
			t.Errorf("--fail-on %s: exit %d, want %d\n%s", failOn, r.code, want, r.stderr)
		}
	}
	api := newAPI(t, "snapshot-status-done.v1.json", 0)
	r := api.run(t, project(t), map[string]string{"VERSIONLOCK_TOKEN": token, "VERSIONLOCK_FAIL_ON": "high"})
	if r.code != ExitFindings || !strings.Contains(r.stderr, "failing: 1 open finding at high or above (--fail-on high)") {
		t.Errorf("from the environment: exit %d\n%s", r.code, r.stderr)
	}
}

func TestNoResultInTime(t *testing.T) {
	api := newAPI(t, "", 0)
	r := api.run(t, project(t), withToken, "--wait", "50ms", "--fail-on", "high")
	if r.code != ExitTimeout || !strings.Contains(r.stderr, "still queued") {
		t.Errorf("exit %d\n%s", r.code, r.stderr)
	}
	api = newAPI(t, "", 0)
	r = api.run(t, project(t), withToken, "--wait", "50ms")
	if r.code != ExitOK {
		t.Errorf("without --fail-on: exit %d", r.code)
	}
}

func TestWaitZeroOnlySends(t *testing.T) {
	api := newAPI(t, "snapshot-status-done.v1.json", 0)
	r := api.run(t, project(t), withToken, "--wait", "0")
	if r.code != ExitOK || api.gets != 0 || len(api.bodies) != 1 {
		t.Errorf("exit %d, %d gets", r.code, api.gets)
	}
}

func TestAFailedSnapshotOrARefusalExitsThree(t *testing.T) {
	api := newAPI(t, "snapshot-status-failed.v1.json", 0)
	r := api.run(t, project(t), withToken)
	if r.code != ExitFailed || !strings.Contains(r.stderr, "gave_up") {
		t.Errorf("failed: exit %d\n%s", r.code, r.stderr)
	}
	api = newAPI(t, "snapshot-status-done.v1.json", 0)
	api.refuse = 401
	r = api.run(t, project(t), withToken)
	if r.code != ExitFailed || !strings.Contains(r.stderr, "HTTP 401 unauthorized") {
		t.Errorf("refused: exit %d\n%s", r.code, r.stderr)
	}
}

func TestJSONAndSummary(t *testing.T) {
	api := newAPI(t, "snapshot-status-done.v1.json", 0)
	summary := filepath.Join(t.TempDir(), "summary.md")
	r := api.run(t, project(t), map[string]string{"VERSIONLOCK_TOKEN": token, "GITHUB_STEP_SUMMARY": summary}, "--json", "--fail-on", "high")
	if r.code != ExitFindings {
		t.Fatalf("exit %d", r.code)
	}
	var s map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &s); err != nil || s["status"] != "done" {
		t.Errorf("stdout %q: %v", r.stdout, err)
	}
	md, err := os.ReadFile(summary)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"### VersionLock",
		"| high | [DRUPAL-CONTRIB-2026-012](https://www.drupal.org/sa-contrib-2026-012) | drupal/webform 6.2.0 | 6.2.10 |",
		"**Failed:** 1 open finding at high or above.",
	} {
		if !strings.Contains(string(md), want) {
			t.Errorf("summary lacks %q:\n%s", want, md)
		}
	}
}

func TestNothingIsSentWhenTheInputIsWrong(t *testing.T) {
	api := newAPI(t, "snapshot-status-done.v1.json", 0)
	root := project(t)
	for name, c := range map[string]struct {
		env  map[string]string
		args []string
		says string
	}{
		"no token":       {nil, nil, "set VERSIONLOCK_TOKEN"},
		"not a token":    {map[string]string{"VERSIONLOCK_TOKEN": "secret"}, nil, "not a site token"},
		"scope":          {withToken, []string{"--scope", "staging"}, "--scope is deployed or repository"},
		"fail-on":        {withToken, []string{"--fail-on", "severe"}, "--fail-on is critical"},
		"fail-on wait":   {withToken, []string{"--fail-on", "high", "--wait", "0"}, "--fail-on needs the result"},
		"runtime":        {withToken, []string{"--runtime", "PHP 8.3"}, "not product=version"},
		"runtime twice":  {withToken, []string{"--runtime", "php=8.3", "--runtime", "php=8.4"}, "names php twice"},
		"outside":        {withToken, []string{"/etc/hostname"}, "outside the root"},
		"plain http":     {map[string]string{"VERSIONLOCK_TOKEN": token, "VERSIONLOCK_URL": "http://versionlock.example/api/v1"}, nil, "must use https"},
		"no lockfile":    {withToken, []string{"--root", filepath.Join(root, "docs")}, "no lockfile in"},
		"missing folder": {withToken, []string{"--root", filepath.Join(root, "nope")}, "is not a folder"},
	} {
		var r run
		if name == "plain http" {
			r = (*fakeAPI)(nil).run(t, root, c.env, c.args...)
		} else {
			r = api.run(t, root, c.env, c.args...)
		}
		if r.code != ExitUsage || !strings.Contains(r.stderr, c.says) {
			t.Errorf("%s: exit %d\n%s", name, r.code, r.stderr)
		}
	}
	if len(api.bodies) != 0 {
		t.Errorf("%d snapshots were sent", len(api.bodies))
	}
}

func TestNamedFilesAndFlagsInAnyOrder(t *testing.T) {
	api := newAPI(t, "snapshot-status-done.v1.json", 0)
	root := project(t)
	r := api.run(t, root, withToken, filepath.Join(root, "web/themes/site/yarn.lock"), "--wait", "0", filepath.Join(root, "docs/notes.txt"))
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	var paths []string
	for _, f := range api.bodies[0]["files"].([]any) {
		paths = append(paths, f.(map[string]any)["path"].(string))
	}
	if !slices.Equal(paths, []string{"web/themes/site/yarn.lock", "docs/notes.txt"}) {
		t.Errorf("files %v", paths)
	}
	if !strings.Contains(r.stderr, "no parser takes docs/notes.txt") {
		t.Errorf("no warning:\n%s", r.stderr)
	}
}

func TestDryRunNeedsNoToken(t *testing.T) {
	r := (*fakeAPI)(nil).run(t, project(t), nil, "--dry-run")
	if r.code != ExitOK {
		t.Fatalf("exit %d\n%s", r.code, r.stderr)
	}
	var body map[string]any
	if err := json.NewDecoder(io.Reader(strings.NewReader(r.stdout))).Decode(&body); err != nil || body["contract"] != 1.0 {
		t.Fatalf("%v %v", body, err)
	}
}
