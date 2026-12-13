// Package cli is the versionlock command.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/VersionLock/versionlock/internal/api"
	"github.com/VersionLock/versionlock/internal/lockfiles"
)

// Exit codes.
const (
	ExitOK       = 0 // sent; under the threshold, if one was set
	ExitFindings = 1 // open findings at or above --fail-on
	ExitUsage    = 2 // flags, token or files are wrong; nothing was sent
	ExitFailed   = 3 // the API refused the snapshot, or could not process it
	ExitTimeout  = 4 // --fail-on was set and no result came within --wait
)

// Collector is the name a snapshot carries (snapshot-api.md §3.2).
const Collector = "versionlock-cli"

// DefaultURL is VersionLock's API.
const DefaultURL = "https://versionlock.com/api/v1"

// Version is set at build time with -ldflags "-X ...cli.Version=1.0.0".
var Version = ""

// version is the CLI's version: the build's, or the module's when
// installed with go install.
func version() string {
	if Version != "" {
		return Version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return strings.TrimPrefix(bi.Main.Version, "v")
	}
	return "dev"
}

// Env reads the environment; tests replace it.
type Env func(string) string

// Run runs the command line and returns the exit code.
func Run(ctx context.Context, args []string, env Env, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return ExitUsage
	}
	switch args[0] {
	case "push":
		return push(ctx, args[1:], env, stdout, stderr)
	case "host":
		return hostCommand(ctx, args[1:], env, stdout, stderr)
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "versionlock %s (contract %d, %s/%s)\n", version(), api.Contract, runtime.GOOS, runtime.GOARCH)
		return ExitOK
	case "help", "--help", "-h":
		usage(stdout)
		return ExitOK
	}
	fmt.Fprintf(stderr, "versionlock: unknown command %q\n\n", args[0])
	usage(stderr)
	return ExitUsage
}

func usage(w io.Writer) {
	fmt.Fprint(w, `VersionLock tells you which of a site's dependencies are vulnerable,
outdated or past end of life. https://versionlock.com

Usage:
  versionlock push [flags] [file ...]   send lockfiles as a site's snapshot
  versionlock host [flags]              send what a server runs as a host's snapshot
  versionlock version

Run "versionlock push -h" or "versionlock host -h" for their flags.
`)
}

type pushOptions struct {
	url, scope, root, failOn, summary string
	recursive, json, dryRun           bool
	wait                              time.Duration
	runtimes                          pairs
	platform                          string
	files                             []string
}

// pairs collects repeated product=version flags.
type pairs []string

func (p *pairs) String() string     { return strings.Join(*p, ",") }
func (p *pairs) Set(v string) error { *p = append(*p, v); return nil }

func push(ctx context.Context, args []string, env Env, stdout, stderr io.Writer) int {
	o := pushOptions{}
	fs := flag.NewFlagSet("push", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.url, "url", or(env("VERSIONLOCK_URL"), DefaultURL), "the API `address` (VERSIONLOCK_URL)")
	fs.StringVar(&o.scope, "scope", or(env("VERSIONLOCK_SCOPE"), "deployed"), "deployed: what the site runs now; repository: what the code on a branch says (VERSIONLOCK_SCOPE)")
	fs.StringVar(&o.root, "root", ".", "the project's `folder`; paths are sent relative to it")
	fs.BoolVar(&o.recursive, "recursive", false, "look for lockfiles in subfolders too")
	fs.BoolVar(&o.recursive, "r", false, "short for -recursive")
	fs.DurationVar(&o.wait, "wait", time.Minute, "how long to wait for the result; 0 sends and stops")
	fs.StringVar(&o.failOn, "fail-on", or(env("VERSIONLOCK_FAIL_ON"), "none"), "exit 1 when open findings reach this `severity`: critical, high, medium, low, any or none (VERSIONLOCK_FAIL_ON)")
	fs.Var(&o.runtimes, "runtime", "a runtime as `product=version`, such as php=8.3.14; repeatable")
	fs.StringVar(&o.platform, "platform", "", "the site's framework or CMS as `product=version`, such as drupal=11.2.5")
	fs.BoolVar(&o.json, "json", false, "print the result as the API's JSON on stdout")
	fs.StringVar(&o.summary, "summary", env("GITHUB_STEP_SUMMARY"), "append a Markdown summary to this `file` (GITHUB_STEP_SUMMARY)")
	fs.BoolVar(&o.dryRun, "dry-run", false, "print the snapshot on stdout and send nothing")
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: versionlock push [flags] [file ...]

Sends the project's lockfiles as a snapshot of one site, waits for the
result and prints it. Without files, it sends every lockfile in --root
(and its subfolders with -r). The site's token is read from
VERSIONLOCK_TOKEN.

Flags:
`)
		fs.PrintDefaults()
		fmt.Fprint(stderr, `
Exit codes: 0 sent, 1 findings at or above --fail-on, 2 nothing sent
(flags, token or files), 3 refused or failed, 4 no result within --wait.
`)
	}
	rest := args
	for {
		if err := fs.Parse(rest); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return ExitOK
			}
			return ExitUsage
		}
		if fs.NArg() == 0 {
			break
		}
		// Flags may follow files: versionlock push composer.lock --wait 0.
		consumed := len(rest) - fs.NArg()
		if consumed > 0 && rest[consumed-1] == "--" {
			o.files = append(o.files, fs.Args()...)
			break
		}
		o.files = append(o.files, fs.Arg(0))
		rest = fs.Args()[1:]
	}

	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "versionlock: "+format+"\n", a...)
		return ExitUsage
	}
	if o.scope != "deployed" && o.scope != "repository" {
		return fail("--scope is deployed or repository, not %q", o.scope)
	}
	threshold, ok := severities[strings.ToLower(o.failOn)]
	if !ok {
		return fail("--fail-on is critical, high, medium, low, any or none, not %q", o.failOn)
	}
	if threshold > 0 && o.wait <= 0 && !o.dryRun {
		return fail("--fail-on needs the result: give --wait a duration, such as 2m")
	}
	runtimes, err := products(o.runtimes)
	if err != nil {
		return fail("--runtime %v", err)
	}
	var platform map[string]string
	if o.platform != "" {
		p, err := products([]string{o.platform})
		if err != nil {
			return fail("--platform %v", err)
		}
		platform = p[0]
	}

	files, err := collect(o, stderr)
	if err != nil {
		return fail("%v", err)
	}
	body, err := json.Marshal(snapshot{
		Contract:    api.Contract,
		Scope:       o.scope,
		CollectedAt: time.Now().UTC().Format(time.RFC3339),
		Collector:   map[string]string{"name": Collector, "version": version()},
		Files:       files,
		Packages:    []any{},
		Runtime:     runtimes,
		Platform:    platform,
	})
	if err != nil {
		return fail("%v", err)
	}
	if len(body) > api.MaxInflated {
		return fail("the snapshot is %d MiB; the API takes at most %d MiB", len(body)>>20, api.MaxInflated>>20)
	}
	if o.dryRun {
		stdout.Write(body)
		fmt.Fprintln(stdout)
		return ExitOK
	}
	if gz, err := api.Gzip(body); err != nil || len(gz) > api.MaxBody {
		return fail("the snapshot is over %d MiB even gzipped; send fewer files", api.MaxBody>>20)
	}

	return deliver(ctx, delivery{
		url: o.url, failOn: o.failOn, threshold: threshold, wait: o.wait,
		json: o.json, summary: o.summary, scope: o.scope, collector: Collector, kind: "site",
		describe: func(w io.Writer, base string) {
			fmt.Fprintf(w, "versionlock: sending %s to %s, scope %s\n", plural(len(files), "file"), base, o.scope)
			for _, f := range files {
				fmt.Fprintf(w, "  %s\n", f.Path)
			}
		},
	}, body, env, stdout, stderr)
}

// delivery says how to send a snapshot and what to do with its result.
type delivery struct {
	url, failOn, summary, scope, collector string
	kind                                   string // site or host, for messages
	threshold                              int
	wait                                   time.Duration
	json                                   bool
	// describe says what is being sent, before it is.
	describe func(w io.Writer, base string)
}

// deliver sends a snapshot with the token in VERSIONLOCK_TOKEN, waits for
// its result and reports it.
func deliver(ctx context.Context, d delivery, body []byte, env Env, stdout, stderr io.Writer) int {
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "versionlock: "+format+"\n", a...)
		return ExitUsage
	}
	token := strings.TrimSpace(env("VERSIONLOCK_TOKEN"))
	if token == "" {
		return fail("set VERSIONLOCK_TOKEN to the %[1]s's token (VersionLock: the %[1]s's page, Token)", d.kind)
	}
	if !api.ValidToken(token) {
		return fail("VERSIONLOCK_TOKEN is not a %s token: one starts with vls_ and has 47 characters", d.kind)
	}
	client, err := api.New(d.url, token, fmt.Sprintf("%s/%s (%s/%s)", d.collector, version(), runtime.GOOS, runtime.GOARCH))
	if err != nil {
		return fail("%v", err)
	}

	d.describe(stderr, client.Base())
	accepted, err := client.Push(ctx, body)
	if err != nil {
		fmt.Fprintf(stderr, "versionlock: not sent: %v\n", err)
		return ExitFailed
	}
	fmt.Fprintf(stderr, "versionlock: snapshot %s %s\n", accepted.SnapshotID, accepted.Status)
	if d.wait <= 0 {
		return ExitOK
	}

	status, raw, err := waitFor(ctx, client, accepted.SnapshotID, d.wait)
	if err != nil {
		fmt.Fprintf(stderr, "versionlock: no result: %v\n", err)
		return ExitFailed
	}
	if d.json && raw != nil {
		stdout.Write(raw)
		fmt.Fprintln(stdout)
	}
	if !status.Finished() {
		fmt.Fprintf(stderr, "versionlock: still %s after %s; the %s's page in VersionLock will show the result\n", status.Status, d.wait, d.kind)
		if d.threshold > 0 {
			return ExitTimeout
		}
		return ExitOK
	}
	if status.Status == api.StatusFailed || status.Result == nil {
		msg := "no result"
		if status.Failure != nil {
			msg = status.Failure.Code + ": " + status.Failure.Message
		}
		fmt.Fprintf(stderr, "versionlock: the snapshot failed: %s\n", msg)
		return ExitFailed
	}
	report(stderr, status.Result)
	over := atOrAbove(status.Result.Findings, d.threshold)
	if d.summary != "" {
		if err := writeSummary(d.summary, d.scope, status.Result, d.threshold, over); err != nil {
			fmt.Fprintf(stderr, "versionlock: the summary was not written: %v\n", err)
		}
	}
	if d.threshold > 0 && over > 0 {
		fmt.Fprintf(stderr, "versionlock: failing: %s at %s or above (--fail-on %s)\n", plural(over, "open finding"), names[d.threshold], d.failOn)
		return ExitFindings
	}
	return ExitOK
}

type snapshot struct {
	Contract    int                 `json:"contract"`
	Scope       string              `json:"scope"`
	CollectedAt string              `json:"collected_at"`
	Collector   map[string]string   `json:"collector"`
	Files       []file              `json:"files"`
	Packages    []any               `json:"packages"`
	Runtime     []map[string]string `json:"runtime"`
	Platform    map[string]string   `json:"platform"`
}

type file struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// collect reads the files to send: those named, or those found.
func collect(o pushOptions, stderr io.Writer) ([]file, error) {
	info, err := os.Stat(o.root)
	if err != nil || !info.IsDir() {
		return nil, fmt.Errorf("--root %s is not a folder", o.root)
	}
	var paths []string
	if len(o.files) > 0 {
		for _, f := range o.files {
			rel, err := lockfiles.Rel(o.root, f)
			if err != nil {
				return nil, fmt.Errorf("%s %v", f, err)
			}
			if !lockfiles.Parsed(rel) {
				fmt.Fprintf(stderr, "versionlock: no parser takes %s; it will be listed as not parsed\n", rel)
			}
			paths = append(paths, rel)
		}
	} else {
		paths, err = lockfiles.Find(o.root, o.recursive)
		if err != nil {
			return nil, err
		}
		if len(paths) == 0 {
			hint := ""
			if !o.recursive {
				hint = "; -r looks in subfolders too"
			}
			return nil, fmt.Errorf("no lockfile in %s%s", o.root, hint)
		}
	}
	if len(paths) > api.MaxFiles {
		return nil, fmt.Errorf("%d files; the API takes at most %d, so name them", len(paths), api.MaxFiles)
	}
	seen := map[string]bool{}
	var out []file
	for _, p := range paths {
		if seen[p] {
			continue
		}
		seen[p] = true
		full := filepath.Join(o.root, filepath.FromSlash(p))
		info, err := os.Stat(full)
		if err != nil {
			return nil, err
		}
		if info.Size() > api.MaxFileContent {
			return nil, fmt.Errorf("%s is %d MiB; the API takes at most %d MiB a file", p, info.Size()>>20, api.MaxFileContent>>20)
		}
		data, err := os.ReadFile(full)
		if err != nil {
			return nil, err
		}
		if !utf8.Valid(data) {
			fmt.Fprintf(stderr, "versionlock: %s is not UTF-8 text; it is sent with the bad bytes replaced\n", p)
		}
		out = append(out, file{Path: p, Content: string(data)})
	}
	return out, nil
}

var productPattern = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// products parses product=version pairs (snapshot-api.md §5.3).
func products(in []string) ([]map[string]string, error) {
	out := []map[string]string{}
	seen := map[string]bool{}
	for _, p := range in {
		name, ver, ok := strings.Cut(p, "=")
		name, ver = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(ver)
		if !ok || !productPattern.MatchString(name) || ver == "" || len(ver) > 64 {
			return nil, fmt.Errorf("%q is not product=version, such as php=8.3.14", p)
		}
		if seen[name] {
			return nil, fmt.Errorf("names %s twice", name)
		}
		seen[name] = true
		out = append(out, map[string]string{"product": name, "version": ver})
	}
	return out, nil
}

// waitFor polls a snapshot every 2 s until it is finished or wait is over.
// When time runs out it returns the last state it read, unfinished.
func waitFor(ctx context.Context, c *api.Client, id string, wait time.Duration) (*api.Status, json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	last := &api.Status{SnapshotID: id, Status: api.StatusQueued}
	var lastRaw json.RawMessage
	for {
		s, raw, err := c.Status(ctx, id)
		switch {
		case err == nil:
			last, lastRaw = s, raw
			if s.Finished() {
				return s, raw, nil
			}
		case ctx.Err() != nil:
			// Time is up; the select below returns.
		default:
			// The client has retried what may be retried; anything else,
			// or a retryable error that outlasted its attempts, is kept
			// polling only while it is retryable.
			var apiErr *api.Error
			if !errors.As(err, &apiErr) || !apiErr.Retryable() {
				return nil, nil, err
			}
		}
		select {
		case <-ctx.Done():
			return last, lastRaw, nil
		case <-time.After(pollEvery):
		}
	}
}

// pollEvery is how often waitFor asks; tests shorten it.
var pollEvery = 2 * time.Second

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
