package cli

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/VersionLock/versionlock/internal/contracttest"
	"github.com/VersionLock/versionlock/internal/host"
)

// debianHost is the machine of the contract's host fixture: Debian 12.8 with
// two PHP versions and nginx installed, and MariaDB in a container.
func debianHost(t *testing.T) (sys *host.System, socket string) {
	t.Helper()
	root := t.TempDir()
	for p, content := range map[string]string{
		"etc/os-release":      "PRETTY_NAME=\"Debian GNU/Linux 12 (bookworm)\"\nID=debian\nVERSION_ID=\"12\"\n",
		"etc/debian_version":  "12.8\n",
		"usr/bin/dpkg-query":  "",
		"usr/bin/php8.3":      "",
		"usr/bin/php7.4":      "",
		"usr/sbin/nginx":      "",
		"usr/local/bin/other": "",
	} {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		mode := os.FileMode(0o644)
		if strings.Contains(p, "bin/") {
			mode = 0o755
		}
		os.WriteFile(full, []byte(content), mode)
	}
	answers := map[string]string{
		"/usr/bin/dpkg-query": "openssh\t1:9.2p1-2+deb12u3\tii \nopenssl\t3.0.15-1~deb12u1\tii \nopenssl\t3.0.15-1~deb12u1\tii \nglibc\t2.36-9+deb12u9\tii \n",
		"/usr/bin/php8.3":     "PHP 8.3.14 (cli) (built: Nov 25 2024 18:23:35) (NTS)\n",
		"/usr/bin/php7.4":     "PHP 7.4.33 (cli) (built: Nov  8 2022 11:33:53) ( NTS )\n",
		"/usr/sbin/nginx":     "nginx version: nginx/1.22.1\n",
	}
	sys = &host.System{Root: root, Run: func(_ context.Context, c host.Command) (host.Output, error) {
		out, ok := answers[c.Path]
		if !ok {
			return host.Output{}, errors.New("not on this machine")
		}
		return host.Output{Stdout: out}, nil
	}}

	dir, err := os.MkdirTemp("", "vl-sock")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket = filepath.Join(dir, "docker.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[{"Id":"aaa","Names":["/db"],"Image":"mariadb:10.6","State":"running"}]`))
	})
	mux.HandleFunc("GET /containers/aaa/json", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"Name":"/db","Image":"sha256:feed","Config":{"Image":"mariadb:10.6","Env":["MARIADB_ROOT_PASSWORD=hunter2","MARIADB_VERSION=1:10.6.20+maria~ubu2204"]}}`))
	})
	mux.HandleFunc("GET /containers/aaa/archive", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("path") != "/etc/os-release" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		content := []byte("ID=ubuntu\nVERSION_ID=\"22.04\"\n")
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Name: "os-release", Typeflag: tar.TypeReg, Size: int64(len(content)), Mode: 0o644})
		tw.Write(content)
		tw.Close()
		w.Write(buf.Bytes())
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return sys, socket
}

func onMachine(t *testing.T, sys *host.System, sockets ...string) {
	t.Helper()
	machine0, usual0 := machine, usualSockets
	machine = func() *host.System { return sys }
	usualSockets = func() []string { return sockets }
	t.Cleanup(func() { machine, usualSockets = machine0, usual0 })
}

func runHost(t *testing.T, env map[string]string, args ...string) run {
	t.Helper()
	var out, errOut bytes.Buffer
	code := Run(context.Background(), append([]string{"host"}, args...), func(k string) string { return env[k] }, &out, &errOut)
	return run{code, out.String(), errOut.String()}
}

// normalised sorts what a host sends in no particular order, and drops what
// differs from run to run.
func normalised(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	delete(m, "collected_at")
	m["collector"].(map[string]any)["version"] = ""
	for _, k := range []string{"packages", "services"} {
		list := m[k].([]any)
		sort.Slice(list, func(i, j int) bool {
			a, _ := json.Marshal(list[i])
			b, _ := json.Marshal(list[j])
			return string(a) < string(b)
		})
	}
	return m
}

func TestHostSendsTheContractsHostSnapshot(t *testing.T) {
	sys, socket := debianHost(t)
	onMachine(t, sys, socket)
	r := runHost(t, nil, "--dry-run")
	if r.code != ExitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	got := normalised(t, []byte(r.stdout))
	want := normalised(t, contracttest.Read(t, "snapshot-request-host.v1.json"))
	if !reflect.DeepEqual(got, want) {
		gj, _ := json.MarshalIndent(got, "", "  ")
		wj, _ := json.MarshalIndent(want, "", "  ")
		t.Errorf("got  %s\nwant %s", gj, wj)
	}
	if strings.Contains(r.stdout, "hunter2") {
		t.Error("a container's secret was sent")
	}
}

func TestHostWithoutContainers(t *testing.T) {
	sys, socket := debianHost(t)
	onMachine(t, sys, socket)
	r := runHost(t, nil, "--dry-run", "--no-containers")
	if r.code != ExitOK || strings.Contains(r.stdout, `"container"`) {
		t.Errorf("exit %d: %s", r.code, r.stdout)
	}
}

func TestHostSendsAndReports(t *testing.T) {
	sys, socket := debianHost(t)
	onMachine(t, sys, socket)
	api := newAPI(t, "snapshot-status-done.v1.json", 0)
	r := runHost(t, map[string]string{"VERSIONLOCK_TOKEN": token}, "--url", api.srv.URL+"/api/v1", "--fail-on", "critical")
	if r.code != ExitFindings && r.code != ExitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	if len(api.bodies) != 1 {
		t.Fatalf("sent %d snapshots", len(api.bodies))
	}
	body := api.bodies[0]
	if body["collector"].(map[string]any)["name"] != HostCollector || body["scope"] != "deployed" {
		t.Errorf("sent %v", body)
	}
	if p := body["platform"].(map[string]any); p["product"] != "debian" || p["version"] != "12.8" {
		t.Errorf("platform %v", p)
	}
	if !strings.Contains(r.stderr, "sending debian 12.8, 3 packages and 5 services") {
		t.Errorf("stderr: %s", r.stderr)
	}
	if ua := api.headers.Get("User-Agent"); !strings.HasPrefix(ua, HostCollector+"/") {
		t.Errorf("User-Agent %q", ua)
	}
}

func TestHostNeedsAHostToken(t *testing.T) {
	sys, socket := debianHost(t)
	onMachine(t, sys, socket)
	r := runHost(t, nil, "--wait", "0")
	if r.code != ExitUsage || !strings.Contains(r.stderr, "the host's token") {
		t.Errorf("exit %d: %s", r.code, r.stderr)
	}
}

func TestHostRefusesWhatItCannotTell(t *testing.T) {
	onMachine(t, &host.System{Root: t.TempDir()})
	r := runHost(t, map[string]string{"VERSIONLOCK_TOKEN": token})
	if r.code != ExitUsage || !strings.Contains(r.stderr, "operating system") {
		t.Errorf("exit %d: %s", r.code, r.stderr)
	}
	if r := runHost(t, nil, "extra"); r.code != ExitUsage {
		t.Errorf("an argument was taken: exit %d", r.code)
	}
	if r := runHost(t, nil, "--fail-on", "high", "--wait", "0"); r.code != ExitUsage {
		t.Errorf("--fail-on without --wait: exit %d", r.code)
	}
}
