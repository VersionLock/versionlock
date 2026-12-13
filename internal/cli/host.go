package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/VersionLock/versionlock/internal/api"
	"github.com/VersionLock/versionlock/internal/host"
)

// HostCollector is the name a host's snapshot carries.
const HostCollector = "versionlock-host"

// machine is the machine "versionlock host" reads; tests replace it.
var machine = func() *host.System { return &host.System{} }

// usualSockets is where container runtimes usually listen; tests replace it.
var usualSockets = func() []string { return host.UsualSockets(os.Getenv("XDG_RUNTIME_DIR"), os.Getuid()) }

type hostOptions struct {
	url, failOn               string
	json, dryRun, noContainer bool
	wait                      time.Duration
	sockets                   pairs
}

// hostSnapshot is a host's snapshot (snapshot-api.md §2.1).
type hostSnapshot struct {
	Contract    int                 `json:"contract"`
	Scope       string              `json:"scope"`
	CollectedAt string              `json:"collected_at"`
	Collector   map[string]string   `json:"collector"`
	Files       []file              `json:"files"`
	Packages    []host.Package      `json:"packages"`
	Runtime     []map[string]string `json:"runtime"`
	Platform    host.Product        `json:"platform"`
	Services    []host.Service      `json:"services"`
}

func hostCommand(ctx context.Context, args []string, env Env, stdout, stderr io.Writer) int {
	o := hostOptions{}
	fs := flag.NewFlagSet("host", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.url, "url", or(env("VERSIONLOCK_URL"), DefaultURL), "the API `address` (VERSIONLOCK_URL)")
	fs.DurationVar(&o.wait, "wait", time.Minute, "how long to wait for the result; 0 sends and stops")
	fs.StringVar(&o.failOn, "fail-on", or(env("VERSIONLOCK_FAIL_ON"), "none"), "exit 1 when open findings reach this `severity`: critical, high, medium, low, any or none (VERSIONLOCK_FAIL_ON)")
	fs.BoolVar(&o.noContainer, "no-containers", false, "do not read the running containers")
	fs.Var(&o.sockets, "socket", "a container runtime's `socket`, such as /run/podman/podman.sock; repeatable (default: where Podman and Docker usually listen)")
	fs.BoolVar(&o.json, "json", false, "print the result as the API's JSON on stdout")
	fs.BoolVar(&o.dryRun, "dry-run", false, "print the snapshot on stdout and send nothing")
	fs.Usage = func() {
		fmt.Fprint(stderr, `Usage: versionlock host [flags]

Sends what this server runs as a snapshot of one host: its operating
system, the system's packages, the programs VersionLock knows (PHP,
nginx, MariaDB, PostgreSQL and others) and its running containers. The
host's token is read from VERSIONLOCK_TOKEN.

Of a container it reads the image, the versions the image states in its
*_VERSION variables, and its /etc/os-release. No other variable of a
container is read into the snapshot.

Flags:
`)
		fs.PrintDefaults()
		fmt.Fprint(stderr, `
Exit codes: 0 sent, 1 findings at or above --fail-on, 2 nothing sent
(flags, token or the system), 3 refused or failed, 4 no result within --wait.
`)
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitOK
		}
		return ExitUsage
	}
	fail := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "versionlock: "+format+"\n", a...)
		return ExitUsage
	}
	if fs.NArg() > 0 {
		return fail("host takes no arguments, not %q", fs.Arg(0))
	}
	threshold, ok := severities[strings.ToLower(o.failOn)]
	if !ok {
		return fail("--fail-on is critical, high, medium, low, any or none, not %q", o.failOn)
	}
	if threshold > 0 && o.wait <= 0 && !o.dryRun {
		return fail("--fail-on needs the result: give --wait a duration, such as 2m")
	}

	snap, err := host.Collect(ctx, machine(), host.Options{
		Containers:   !o.noContainer,
		Sockets:      o.sockets,
		UsualSockets: usualSockets(),
	})
	if err != nil {
		return fail("%v", err)
	}
	for _, n := range snap.Notes {
		fmt.Fprintf(stderr, "versionlock: %s\n", n)
	}
	if len(snap.Packages) > api.MaxExplicitPkgs {
		return fail("%d packages; the API takes at most %d", len(snap.Packages), api.MaxExplicitPkgs)
	}
	body, err := json.Marshal(hostSnapshot{
		Contract:    api.Contract,
		Scope:       "deployed",
		CollectedAt: time.Now().UTC().Format(time.RFC3339),
		Collector:   map[string]string{"name": HostCollector, "version": version()},
		Files:       []file{},
		Packages:    snap.Packages,
		Runtime:     []map[string]string{},
		Platform:    snap.Platform,
		Services:    snap.Services,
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

	return deliver(ctx, delivery{
		url: o.url, failOn: o.failOn, threshold: threshold, wait: o.wait,
		json: o.json, scope: "deployed", collector: HostCollector, kind: "host",
		describe: func(w io.Writer, base string) {
			fmt.Fprintf(w, "versionlock: sending %s %s, %s and %s to %s\n",
				snap.Platform.Product, snap.Platform.Version,
				plural(len(snap.Packages), "package"), plural(len(snap.Services), "service"), base)
			for _, s := range snap.Services {
				fmt.Fprintf(w, "  %s: %s %s\n", s.Name, s.Product, s.Version)
			}
		},
	}, body, env, stdout, stderr)
}
