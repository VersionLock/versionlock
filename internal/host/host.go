// Package host collects what a server runs, for VersionLock's host
// snapshots (snapshot-api.md §2.1): its operating system, the system's
// packages, the programs installed on it and its running containers.
//
// Much of it is ported from upkeep (github.com/valicm/upkeep), which reports
// a machine's pending updates: reading os-release, running a package
// manager with a fixed environment, and talking to Docker or Podman over
// their socket.
package host

import (
	"context"
	"errors"
	"fmt"
	"regexp"
)

// Options says what to collect.
type Options struct {
	// Containers reads the running containers.
	Containers bool
	// Sockets are the container runtimes' sockets; empty means the usual
	// places (UsualSockets), where a missing one is no error.
	Sockets []string
	// UsualSockets is where runtimes usually listen; tests replace it.
	UsualSockets []string
}

// Snapshot is what a host sends, beside the fields every snapshot has.
type Snapshot struct {
	Platform Product
	Packages []Package
	Services []Service
	// Notes says what could not be read. None of it stops a snapshot.
	Notes []string
}

// MaxServices is the most services the API takes (snapshot-api.md §3.1).
const MaxServices = 500

// serviceName is the pattern of a service's name (snapshot-api.md §3.2).
var serviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@+/-]{0,127}$`)

// Collect reads the machine. Only the operating system is required: without
// it the host has no platform, and nothing is sent.
func Collect(ctx context.Context, s *System, o Options) (*Snapshot, error) {
	rel := ReadOSRelease(s.Root)
	platform, ok := OS(rel, debianVersion(s, rel))
	if !ok {
		return nil, errors.New("cannot tell the operating system: /etc/os-release names no ID and VERSION_ID")
	}
	snap := &Snapshot{Platform: platform, Packages: []Package{}, Services: []Service{}}

	pkgs, err := Packages(ctx, s, rel)
	switch {
	case errors.Is(err, ErrNoEcosystem):
		snap.Notes = append(snap.Notes, fmt.Sprintf("%s has no package advisories VersionLock reads: only its end of life is checked", platform.Product))
	case err != nil:
		snap.Notes = append(snap.Notes, "packages not read: "+err.Error())
	default:
		snap.Packages = pkgs
	}

	services := Installed(ctx, s)
	if o.Containers {
		sockets, named := o.Sockets, true
		if len(sockets) == 0 {
			sockets, named = o.UsualSockets, false
		}
		running, errs := Containers(ctx, sockets, named)
		for _, err := range errs {
			snap.Notes = append(snap.Notes, "containers: "+err.Error())
		}
		services = append(services, ContainerServices(running)...)
	}
	seen := map[[2]string]bool{}
	for _, sv := range services {
		key := [2]string{sv.Name, sv.Product}
		if seen[key] || !serviceName.MatchString(sv.Name) || !slug.MatchString(sv.Product) || sv.Version == "" || len(sv.Version) > maxVersion {
			continue
		}
		seen[key] = true
		snap.Services = append(snap.Services, sv)
	}
	if len(snap.Services) > MaxServices {
		snap.Notes = append(snap.Notes, fmt.Sprintf("%d services; the first %d are sent", len(snap.Services), MaxServices))
		snap.Services = snap.Services[:MaxServices]
	}
	return snap, nil
}

// debianVersion reads /etc/debian_version, which only Debian believes.
func debianVersion(s *System, rel map[string]string) string {
	if rel["ID"] != "debian" {
		return ""
	}
	return firstLine(s.path("/etc/debian_version"))
}
