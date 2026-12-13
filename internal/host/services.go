package host

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Service is something that runs on a host: a program installed on it, or a
// running container (snapshot-api.md §3.2).
type Service struct {
	Name    string  `json:"name"`
	Kind    string  `json:"kind"`
	Product string  `json:"product"`
	Version string  `json:"version"`
	Image   *string `json:"image"`
}

// Kinds of service.
const (
	KindInstalled = "installed"
	KindContainer = "container"
)

// probeTimeout bounds one program's answer to --version.
const probeTimeout = 5 * time.Second

// A probe asks one program its version.
type probe struct {
	binary  string         // the program's name in the search path
	args    []string       // what makes it print its version
	pattern *regexp.Regexp // the version is its first group
	product string         // the endoflife.date slug; "" lets decide choose
	name    string         // the service's name; "" is the binary's
	// decide picks the product from the output, for a program two products
	// install under one name.
	decide func(out string) string
}

var (
	dotted3   = `([0-9]+\.[0-9]+(?:\.[0-9]+)?)`
	phpBinary = regexp.MustCompile(`^php[0-9]+(\.[0-9]+)?$`)
)

// probes lists the programs looked for. Each is optional: one that is
// missing, fails or prints something else is left out.
var probes = []probe{
	{binary: "nginx", args: []string{"-v"}, pattern: regexp.MustCompile(`nginx/` + dotted3), product: "nginx"},
	{binary: "apache2", args: []string{"-v"}, pattern: regexp.MustCompile(`Apache/` + dotted3), product: "apache-http-server"},
	{binary: "httpd", args: []string{"-v"}, pattern: regexp.MustCompile(`Apache/` + dotted3), product: "apache-http-server"},
	{binary: "mariadbd", args: []string{"--version"}, pattern: regexp.MustCompile(`Ver ` + dotted3), decide: mysqlOrMariaDB},
	{binary: "mysqld", args: []string{"--version"}, pattern: regexp.MustCompile(`Ver ` + dotted3), decide: mysqlOrMariaDB},
	{binary: "redis-server", args: []string{"--version"}, pattern: regexp.MustCompile(`v=` + dotted3), product: "redis", name: "redis"},
	{binary: "valkey-server", args: []string{"--version"}, pattern: regexp.MustCompile(`v=` + dotted3), product: "valkey", name: "valkey"},
	{binary: "node", args: []string{"--version"}, pattern: regexp.MustCompile(`^v` + dotted3), product: "nodejs"},
	{binary: "python3", args: []string{"--version"}, pattern: regexp.MustCompile(`Python ` + dotted3), product: "python"},
	{binary: "dockerd", args: []string{"--version"}, pattern: regexp.MustCompile(`version ` + dotted3), product: "docker-engine", name: "docker"},
	{binary: "podman", args: []string{"--version"}, pattern: regexp.MustCompile(`version ` + dotted3), product: "podman"},
}

// mysqlOrMariaDB tells MariaDB from MySQL, which both ship a mysqld.
func mysqlOrMariaDB(out string) string {
	if strings.Contains(out, "MariaDB") {
		return "mariadb"
	}
	return "mysql"
}

var (
	phpVersion      = regexp.MustCompile(`(?m)^PHP ` + dotted3)
	postgresVersion = regexp.MustCompile(`\(PostgreSQL\) ` + dotted3)
)

// postgresGlobs are where PostgreSQL keeps one server per major version:
// Debian's and Ubuntu's packages, and the PostgreSQL project's RPMs.
var postgresGlobs = []string{"/usr/lib/postgresql/*/bin/postgres", "/usr/pgsql-*/bin/postgres"}

// Installed asks the programs VersionLock knows for their versions. Several
// PHP versions side by side are each a service, named by their binary
// (php7.4, php8.3); so are several PostgreSQL servers (postgresql-16).
func Installed(ctx context.Context, s *System) []Service {
	var out []Service
	seen := map[string]bool{} // real paths already asked
	ask := func(path string, args []string, timeout time.Duration) (string, bool) {
		real := s.real(path)
		if seen[real] {
			return "", false
		}
		seen[real] = true
		o, err := s.run(ctx, Command{Path: path, Args: args, Timeout: timeout})
		if err != nil {
			return "", false
		}
		return o.Stdout + "\n" + o.Stderr, true
	}
	add := func(name, product, version string) {
		out = append(out, Service{Name: name, Kind: KindInstalled, Product: product, Version: version})
	}

	for _, bin := range phpBinaries(s) {
		if text, ok := ask(bin, []string{"-v"}, probeTimeout); ok {
			if m := phpVersion.FindStringSubmatch(text); m != nil {
				add(filepath.Base(bin), "php", m[1])
			}
		}
	}

	for _, glob := range postgresGlobs {
		matches, _ := filepath.Glob(s.path(glob))
		sort.Strings(matches)
		for _, m := range matches {
			p := strings.TrimPrefix(m, s.Root)
			if !s.executable(p) {
				continue
			}
			if text, ok := ask(p, []string{"--version"}, probeTimeout); ok {
				if v := postgresVersion.FindStringSubmatch(text); v != nil {
					major, _, _ := strings.Cut(v[1], ".")
					add("postgresql-"+major, "postgresql", v[1])
				}
			}
		}
	}
	if p, ok := s.LookPath("postgres"); ok {
		if text, ok := ask(p, []string{"--version"}, probeTimeout); ok {
			if v := postgresVersion.FindStringSubmatch(text); v != nil {
				major, _, _ := strings.Cut(v[1], ".")
				add("postgresql-"+major, "postgresql", v[1])
			}
		}
	}

	for _, pr := range probes {
		path, ok := s.LookPath(pr.binary)
		if !ok && (pr.binary == "mariadbd" || pr.binary == "mysqld") {
			// Red Hat's packages keep the server in /usr/libexec.
			if p := "/usr/libexec/" + pr.binary; s.executable(p) {
				path, ok = p, true
			}
		}
		if !ok {
			continue
		}
		text, ok := ask(path, pr.args, probeTimeout)
		if !ok {
			continue
		}
		m := pr.pattern.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		product, name := pr.product, pr.name
		if pr.decide != nil {
			product = pr.decide(text)
			name = product // mariadb or mysql, whichever binary answered
		}
		if name == "" {
			name = pr.binary
		}
		add(name, product, m[1])
	}
	return out
}

// phpBinaries lists the PHP command-line binaries: versioned ones first
// (php7.4, php8.3, as Debian's and Ondřej Surý's packages install them), so
// that "php", usually a link to one of them, is asked only when it is not.
func phpBinaries(s *System) []string {
	var versioned []string
	seen := map[string]bool{}
	for _, dir := range s.dirs() {
		entries, err := os.ReadDir(s.path(dir))
		if err != nil {
			continue
		}
		for _, e := range entries {
			name := e.Name()
			if !phpBinary.MatchString(name) || seen[name] {
				continue
			}
			p := filepath.Join(dir, name)
			if s.executable(p) {
				seen[name] = true
				versioned = append(versioned, p)
			}
		}
	}
	sort.Strings(versioned)
	if p, ok := s.LookPath("php"); ok {
		versioned = append(versioned, p)
	}
	return versioned
}
