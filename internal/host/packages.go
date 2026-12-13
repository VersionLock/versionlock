package host

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Package is one operating system package (snapshot-api.md §5.1).
type Package struct {
	Ecosystem string `json:"ecosystem"`
	Name      string `json:"name"`
	Version   string `json:"version"`
	Direct    *bool  `json:"direct"` // always null for a system's packages
}

// The ecosystems the API takes for a host's packages, as OSV writes them
// (snapshot-api.md §5.1). Only these are read: OSV has no other system that
// VersionLock matches.
var ecosystemPatterns = map[string]*regexp.Regexp{
	"debian":    regexp.MustCompile(`^Debian:[0-9]{1,2}$`),
	"ubuntu":    regexp.MustCompile(`^Ubuntu:[0-9]{2}\.[0-9]{2}(:LTS)?$`),
	"alpine":    regexp.MustCompile(`^Alpine:v[0-9]+\.[0-9]+$`),
	"rocky":     regexp.MustCompile(`^Rocky Linux:[0-9]{1,2}$`),
	"almalinux": regexp.MustCompile(`^AlmaLinux:[0-9]{1,2}$`),
}

// ErrNoEcosystem means the system's packages have no ecosystem VersionLock
// matches: Red Hat Enterprise Linux, Fedora, FreeBSD and the rest report
// their end of life only.
var ErrNoEcosystem = errors.New("no package ecosystem for this system")

// Ecosystem names the OSV ecosystem of the system's packages, release
// included: Debian:12, Ubuntu:24.04:LTS, Alpine:v3.20, Rocky Linux:9,
// AlmaLinux:9.
func Ecosystem(rel map[string]string) (string, error) {
	id := strings.ToLower(rel["ID"])
	versionID := strings.TrimSpace(rel["VERSION_ID"])
	major, _, _ := strings.Cut(versionID, ".")
	var e string
	switch id {
	case "debian":
		e = "Debian:" + major
	case "ubuntu":
		e = "Ubuntu:" + versionID
		if strings.Contains(rel["VERSION"], "LTS") {
			e += ":LTS"
		}
	case "alpine":
		parts := strings.SplitN(versionID, ".", 3)
		if len(parts) >= 2 {
			e = "Alpine:v" + parts[0] + "." + leadingDigits(parts[1])
		}
	case "rocky":
		e = "Rocky Linux:" + major
	case "almalinux":
		e = "AlmaLinux:" + major
	default:
		return "", ErrNoEcosystem
	}
	if p := ecosystemPatterns[id]; e == "" || !p.MatchString(e) {
		return "", fmt.Errorf("%w: %s %q", ErrNoEcosystem, id, versionID)
	}
	return e, nil
}

func leadingDigits(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i]
}

// packageTimeout bounds one package manager's answer. Listing installed
// packages reads a local database; anything slower is stuck.
const packageTimeout = 2 * time.Minute

// Packages lists the installed packages of the system os-release describes,
// as the API wants them: Debian and Ubuntu by source package, Alpine by
// origin, Rocky Linux and AlmaLinux by binary package (snapshot-api.md §5.1).
// They come sorted and without duplicates.
func Packages(ctx context.Context, s *System, rel map[string]string) ([]Package, error) {
	ecosystem, err := Ecosystem(rel)
	if err != nil {
		return nil, err
	}
	var pairs [][2]string
	switch strings.ToLower(rel["ID"]) {
	case "debian", "ubuntu":
		pairs, err = dpkg(ctx, s)
	case "alpine":
		pairs, err = apk(s)
	case "rocky", "almalinux":
		pairs, err = rpm(ctx, s)
	}
	if err != nil {
		return nil, err
	}
	seen := map[[2]string]bool{}
	out := []Package{}
	for _, p := range pairs {
		if p[0] == "" || p[1] == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, Package{Ecosystem: ecosystem, Name: p[0], Version: p[1]})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Version < out[j].Version
	})
	return out, nil
}

// dpkg lists source packages and their versions. A binary package names its
// source and the source's version; Debian's and Ubuntu's advisories are
// written against those.
func dpkg(ctx context.Context, s *System) ([][2]string, error) {
	path, ok := s.LookPath("dpkg-query")
	if !ok {
		return nil, errors.New("dpkg-query is not installed")
	}
	c := Command{Path: path, Args: []string{"-W", "-f", `${source:Package}\t${source:Version}\t${db:Status-Abbrev}\n`}, Timeout: packageTimeout}
	out, err := s.run(ctx, c)
	if err != nil {
		return nil, err
	}
	if out.Code != 0 {
		return nil, failure(c, out)
	}
	return parseDpkg(out.Stdout), nil
}

// parseDpkg reads dpkg-query's lines. The status's second letter says what
// is on disk: "n" (not installed) and "c" (only configuration files left)
// are not packages the system runs.
func parseDpkg(text string) [][2]string {
	var out [][2]string
	for line := range strings.Lines(text) {
		f := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
		if len(f) < 3 {
			continue
		}
		status := f[2]
		if len(status) < 2 || status[1] == 'n' || status[1] == 'c' {
			continue
		}
		out = append(out, [2]string{strings.TrimSpace(f[0]), strings.TrimSpace(f[1])})
	}
	return out
}

// apk reads Alpine's database of installed packages, which needs neither
// root nor the network. Each package names its origin, the source package
// Alpine's advisories are written against.
func apk(s *System) ([][2]string, error) {
	f, err := os.Open(s.path("/lib/apk/db/installed"))
	if err != nil {
		return nil, fmt.Errorf("reading Alpine's installed packages: %w", err)
	}
	defer f.Close()
	return parseApk(bufio.NewScanner(f))
}

func parseApk(sc *bufio.Scanner) ([][2]string, error) {
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	var out [][2]string
	var name, version, origin string
	flush := func() {
		if origin == "" {
			origin = name
		}
		if origin != "" && version != "" {
			out = append(out, [2]string{origin, version})
		}
		name, version, origin = "", "", ""
	}
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "P:"):
			name = line[2:]
		case strings.HasPrefix(line, "V:"):
			version = line[2:]
		case strings.HasPrefix(line, "o:"):
			origin = line[2:]
		}
	}
	flush()
	return out, sc.Err()
}

// rpm lists binary packages with [epoch:]version-release. AlmaLinux's and
// Rocky Linux's advisories name binary packages, and write no epoch of 0.
func rpm(ctx context.Context, s *System) ([][2]string, error) {
	path, ok := s.LookPath("rpm")
	if !ok {
		return nil, errors.New("rpm is not installed")
	}
	c := Command{Path: path, Args: []string{"-qa", "--qf", `%{NAME}\t%|EPOCH?{%{EPOCH}:}:{}|%{VERSION}-%{RELEASE}\n`}, Timeout: packageTimeout}
	out, err := s.run(ctx, c)
	if err != nil {
		return nil, err
	}
	if out.Code != 0 {
		return nil, failure(c, out)
	}
	return parseRpm(out.Stdout), nil
}

func parseRpm(text string) [][2]string {
	var out [][2]string
	for line := range strings.Lines(text) {
		name, version, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if !ok || name == "gpg-pubkey" { // the keys rpm trusts, not software
			continue
		}
		version = strings.TrimPrefix(version, "0:")
		out = append(out, [2]string{name, version})
	}
	return out
}
