package host

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Containers on a host are read from the container runtime's API over its
// unix socket, as upkeep does: Docker's API, which Podman serves too. Each
// running container gives the programs its image says it runs, from the
// image's *_VERSION variables or else its tag, and its own operating system,
// from its /etc/os-release.
//
// A container's environment holds its secrets as often as its versions.
// Only the variables named in versionVars are looked at, and only the
// version in them is kept: no other value leaves the runtime's answer.

const (
	// requestTimeout bounds one call. The runtime is local, so anything
	// slower is stuck.
	requestTimeout = 10 * time.Second
	// socketTimeout bounds all calls to one runtime.
	socketTimeout = 2 * time.Minute
	// maxBody caps what is read of one answer.
	maxBody = 16 << 20
	// maxOSRelease caps what is read of a container's os-release.
	maxOSRelease = 64 << 10
	// maxImage is the longest image reference the API takes.
	maxImage = 512
)

// UsualSockets lists where a runtime listens when nobody says otherwise:
// rootful Podman (Linux, then FreeBSD), this user's rootless Podman, Docker,
// this user's rootless Docker.
func UsualSockets(runtimeDir string, uid int) []string {
	if runtimeDir == "" {
		runtimeDir = "/run/user/" + strconv.Itoa(uid)
	}
	return []string{
		"/run/podman/podman.sock",
		"/var/run/podman/podman.sock",
		filepath.Join(runtimeDir, "podman", "podman.sock"),
		"/var/run/docker.sock",
		filepath.Join(runtimeDir, "docker.sock"),
	}
}

// versionVars maps the variables official images set to the product they
// name. The value is cleaned by cleanVersion.
var versionVars = map[string]string{
	"PHP_VERSION":       "php",
	"NODE_VERSION":      "nodejs",
	"PYTHON_VERSION":    "python",
	"RUBY_VERSION":      "ruby",
	"GOLANG_VERSION":    "go",
	"MARIADB_VERSION":   "mariadb",
	"MYSQL_VERSION":     "mysql",
	"PG_VERSION":        "postgresql",
	"REDIS_VERSION":     "redis",
	"VALKEY_VERSION":    "valkey",
	"MONGO_VERSION":     "mongodb",
	"RABBITMQ_VERSION":  "rabbitmq",
	"TOMCAT_VERSION":    "tomcat",
	"MEMCACHED_VERSION": "memcached",
	"VARNISH_VERSION":   "varnish",
	"HAPROXY_VERSION":   "haproxy",
	"CADDY_VERSION":     "caddy",
	"NGINX_VERSION":     "nginx",
	"HTTPD_VERSION":     "apache-http-server",
	"DRUPAL_VERSION":    "drupal",
	"WORDPRESS_VERSION": "wordpress",
	"COMPOSER_VERSION":  "composer",
	"SOLR_VERSION":      "solr",
	"JAVA_VERSION":      "eclipse-temurin", // only Temurin's "jdk-21.0.5+11"; see fromEnv
}

// imageProducts maps an image's last path segment to the product its tag
// names, for images that set no version variable (Traefik, Elasticsearch)
// or set one this does not know.
var imageProducts = map[string]string{
	"mariadb":         "mariadb",
	"mysql":           "mysql",
	"postgres":        "postgresql",
	"redis":           "redis",
	"valkey":          "valkey",
	"nginx":           "nginx",
	"httpd":           "apache-http-server",
	"php":             "php",
	"node":            "nodejs",
	"python":          "python",
	"ruby":            "ruby",
	"golang":          "go",
	"mongo":           "mongodb",
	"rabbitmq":        "rabbitmq",
	"tomcat":          "tomcat",
	"memcached":       "memcached",
	"varnish":         "varnish",
	"haproxy":         "haproxy",
	"traefik":         "traefik",
	"caddy":           "caddy",
	"elasticsearch":   "elasticsearch",
	"opensearch":      "opensearch",
	"eclipse-temurin": "eclipse-temurin",
	"drupal":          "drupal",
	"wordpress":       "wordpress",
	"composer":        "composer",
	"solr":            "solr",
}

// leadingVersion is the numbers at the start of a version: 10.6.20 of
// "10.6.20+maria~ubu2204", 16 of "16-alpine".
var leadingVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+)*`)

// cleanVersion reads the version a variable or a tag states, without the
// packaging around it: "1:10.6.20+maria~ubu2204" is 10.6.20, "v2.8.4" is
// 2.8.4, "jdk-21.0.5+11" is 21.0.5, "8.3-fpm-alpine" is 8.3. It returns ""
// when the value does not start with a version ("latest", "lts").
func cleanVersion(v string) string {
	v = strings.TrimSpace(v)
	if epoch, rest, ok := strings.Cut(v, ":"); ok && epoch != "" && strings.Trim(epoch, "0123456789") == "" {
		v = rest
	}
	v = strings.TrimPrefix(v, "jdk-")
	v = strings.TrimPrefix(v, "v")
	return leadingVersion.FindString(v)
}

// fromEnv reads the products an image names in its environment. Only the
// names in versionVars are looked at.
func fromEnv(env []string) map[string]string {
	out := map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		product, known := versionVars[k]
		if !ok || !known {
			continue
		}
		if k == "JAVA_VERSION" && !strings.HasPrefix(v, "jdk-") {
			continue // another vendor's Java: not Temurin's cycles
		}
		if version := cleanVersion(v); version != "" {
			out[product] = version
		}
	}
	return out
}

// Running is one running container, as far as VersionLock needs it.
type Running struct {
	Name  string
	Image string // fully qualified reference
	// Products holds what the variables of versionVars name, by product;
	// nothing else of the container's environment is kept.
	Products map[string]string
	// OSRelease and DebianVersion are the container's own.
	OSRelease     map[string]string
	DebianVersion string
}

// ContainerServices turns the running containers into services: one for
// each product the image names, and one for its operating system. A product
// named by a variable wins over the image's tag.
func ContainerServices(running []Running) []Service {
	var out []Service
	for _, r := range running {
		var image *string
		if r.Image != "" && len(r.Image) <= maxImage {
			image = &r.Image
		}
		products := map[string]string{}
		for p, v := range r.Products {
			products[p] = v
		}
		ref := parseReference(r.Image)
		base := ref.repo[strings.LastIndexByte(ref.repo, '/')+1:]
		if product, ok := imageProducts[base]; ok && products[product] == "" {
			if v := cleanVersion(ref.tag); v != "" {
				products[product] = v
			}
		}
		names := make([]string, 0, len(products))
		for p := range products {
			names = append(names, p)
		}
		sort.Strings(names)
		for _, p := range names {
			if !slug.MatchString(p) || len(products[p]) > maxVersion {
				continue
			}
			out = append(out, Service{Name: r.Name, Kind: KindContainer, Product: p, Version: products[p], Image: image})
		}
		if sys, ok := OS(r.OSRelease, r.DebianVersion); ok && products[sys.Product] == "" {
			out = append(out, Service{Name: r.Name, Kind: KindContainer, Product: sys.Product, Version: sys.Version, Image: image})
		}
	}
	return out
}

// Containers asks every socket it finds for its running containers. A
// machine can run Podman and Docker side by side, and both are read. A
// socket that is not there is not an error unless it was named.
func Containers(ctx context.Context, sockets []string, named bool) ([]Running, []error) {
	var out []Running
	var errs []error
	asked := map[string]bool{}
	seen := map[string]bool{} // container IDs: rootful Podman may answer on two sockets
	for _, p := range sockets {
		real, err := locate(p)
		if err != nil {
			if named {
				errs = append(errs, err)
			}
			continue
		}
		if asked[real] {
			continue
		}
		asked[real] = true
		found, err := inspectAll(ctx, real)
		if err != nil {
			errs = append(errs, err)
		}
		for _, f := range found {
			if seen[f.id] {
				continue
			}
			seen[f.id] = true
			out = append(out, f.Running)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, errs
}

// locate checks that path is a socket and says where it really is.
func locate(p string) (string, error) {
	info, err := os.Stat(p)
	if err != nil {
		return "", fmt.Errorf("the container runtime's socket: %w", err)
	}
	if info.Mode()&fs.ModeSocket == 0 {
		return "", fmt.Errorf("the container runtime's socket: %s is not a socket", p)
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real, nil
	}
	return p, nil
}

type running struct {
	Running
	id string
}

// inspectAll reads the running containers behind one socket. It returns
// what it could read with an error for what it could not, so one broken
// container does not hide the others.
func inspectAll(ctx context.Context, socket string) ([]running, error) {
	ctx, cancel := context.WithTimeout(ctx, socketTimeout)
	defer cancel()
	c := dial(socket)
	defer c.close()

	var listed []listed
	if _, err := c.get(ctx, "/containers/json?all=true", &listed); err != nil {
		return nil, fmt.Errorf("listing the containers on %s: %w", socket, err)
	}
	var out []running
	var errs []error
	for _, l := range listed {
		// "restarting" is a container between two attempts of its restart
		// policy: still in use. Podman refuses the filter that would leave
		// stopped ones out, so they are dropped here.
		if l.State != "running" && l.State != "restarting" {
			continue
		}
		if l.Image == "" || infraImage(parseReference(l.Image)) {
			continue // a pod's infra container runs nothing of its own
		}
		var d inspected
		_, err := c.get(ctx, "/containers/"+url.PathEscape(l.ID)+"/json", &d)
		switch {
		case isNotFound(err):
			continue // removed since the list was made
		case err != nil:
			errs = append(errs, fmt.Errorf("inspecting container %s on %s: %w", short(l.ID), socket, err))
			continue
		}
		configured := l.Image
		if d.Config.Image != "" {
			configured = d.Config.Image
		}
		name := strings.TrimPrefix(d.Name, "/")
		if name == "" && len(l.Names) > 0 {
			name = strings.TrimPrefix(l.Names[0], "/")
		}
		if name == "" || imageID(configured, d.Image) {
			// Run from an image ID: there is no name to read a product from,
			// and the image's own names say more.
			if img, err := c.image(ctx, d.Image); err == nil && len(img.RepoTags) > 0 {
				configured = img.RepoTags[0]
			}
		}
		r := running{id: l.ID, Running: Running{
			Name:     name,
			Image:    parseReference(configured).String(),
			Products: fromEnv(d.Config.Env),
		}}
		d.Config.Env = nil // nothing else of it is kept
		r.OSRelease, r.DebianVersion = c.osRelease(ctx, l.ID)
		out = append(out, r)
	}
	return out, errors.Join(errs...)
}

// osRelease reads a container's /etc/os-release through the archive API,
// following the link most images make to /usr/lib/os-release.
func (c *client) osRelease(ctx context.Context, id string) (map[string]string, string) {
	rel := map[string]string{}
	for _, p := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		if b, ok := c.file(ctx, id, p, 3); ok {
			rel = ParseOSRelease(b)
			break
		}
	}
	var debianVersion string
	if rel["ID"] == "debian" {
		if b, ok := c.file(ctx, id, "/etc/debian_version", 0); ok {
			line, _, _ := strings.Cut(string(b), "\n")
			debianVersion = strings.TrimSpace(line)
		}
	}
	return rel, debianVersion
}

// file reads one small file of a container, following up to hops links.
func (c *client) file(ctx context.Context, id, p string, hops int) ([]byte, bool) {
	body, err := c.fetch(ctx, "/containers/"+url.PathEscape(id)+"/archive?path="+url.QueryEscape(p))
	if err != nil {
		return nil, false
	}
	tr := tar.NewReader(bytes.NewReader(body))
	h, err := tr.Next()
	if err != nil {
		return nil, false
	}
	switch h.Typeflag {
	case tar.TypeSymlink:
		if hops <= 0 {
			return nil, false
		}
		target := h.Linkname
		if !path.IsAbs(target) {
			target = path.Join(path.Dir(p), target)
		}
		return c.file(ctx, id, path.Clean(target), hops-1)
	case tar.TypeReg:
		b, err := io.ReadAll(io.LimitReader(tr, maxOSRelease))
		return b, err == nil
	}
	return nil, false
}

// client speaks HTTP to a runtime over its unix socket.
type client struct {
	socket string
	http   *http.Client
}

func dial(socket string) *client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		},
		MaxIdleConns: 1,
	}
	return &client{socket: socket, http: &http.Client{Transport: transport}}
}

func (c *client) close() { c.http.CloseIdleConnections() }

// listed is one entry of GET /containers/json.
type listed struct {
	ID    string   `json:"Id"`
	Names []string `json:"Names"`
	Image string   `json:"Image"`
	State string   `json:"State"`
}

// inspected is what GET /containers/{id}/json adds to the list.
type inspected struct {
	Name   string `json:"Name"`
	Image  string `json:"Image"` // the image's ID
	Config struct {
		Image string   `json:"Image"` // the reference the container was created with
		Env   []string `json:"Env"`
	} `json:"Config"`
}

type imageInfo struct {
	RepoTags []string `json:"RepoTags"`
}

func (c *client) image(ctx context.Context, id string) (imageInfo, error) {
	var out imageInfo
	_, err := c.get(ctx, "/images/"+url.PathEscape(id)+"/json", &out)
	return out, err
}

// statusError is an answer other than 200.
type statusError struct {
	code    int
	message string
}

func (e *statusError) Error() string {
	if e.message == "" {
		return fmt.Sprintf("the runtime answered %d", e.code)
	}
	return fmt.Sprintf("the runtime answered %d: %s", e.code, e.message)
}

func isNotFound(err error) bool {
	var se *statusError
	return errors.As(err, &se) && se.code == http.StatusNotFound
}

// get makes one call and decodes its JSON answer into "into".
func (c *client) get(ctx context.Context, p string, into any) (http.Header, error) {
	body, header, err := c.do(ctx, p)
	if err != nil {
		return nil, err
	}
	if into != nil {
		if err := json.Unmarshal(body, into); err != nil {
			return nil, fmt.Errorf("reading the answer: %w", err)
		}
	}
	return header, nil
}

// fetch makes one call and returns its answer as it is.
func (c *client) fetch(ctx context.Context, p string) ([]byte, error) {
	body, _, err := c.do(ctx, p)
	return body, err
}

func (c *client) do(ctx context.Context, p string) ([]byte, http.Header, error) {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	// The host only makes a valid URL: the connection goes to the socket.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://localhost"+p, nil)
	if err != nil {
		return nil, nil, err
	}
	res, err := c.http.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // the made-up URL says nothing
		}
		return nil, nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return nil, nil, fmt.Errorf("reading the answer: %w", err)
	}
	if res.StatusCode != http.StatusOK {
		var problem struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(body, &problem)
		return nil, nil, &statusError{code: res.StatusCode, message: tail(problem.Message)}
	}
	if len(body) > maxBody {
		return nil, nil, fmt.Errorf("the answer is larger than %d MiB", maxBody>>20)
	}
	return body, res.Header, nil
}

// short keeps enough of an ID to find the container with.
func short(id string) string {
	id = strings.TrimPrefix(id, "sha256:")
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// reference is an image reference taken apart: "docker.io/library/mariadb:11.4"
// is the repository "docker.io/library/mariadb" with the tag "11.4".
type reference struct {
	repo   string
	tag    string
	digest string
}

// parseReference reads a reference the way a runtime does and fills in what
// Docker leaves out: Docker shows "redis" where Podman shows
// "docker.io/library/redis:latest". The rules are splitDockerDomain's in
// github.com/distribution/reference. Ported from upkeep.
func parseReference(s string) reference {
	var ref reference
	name := s
	if at := strings.IndexByte(name, '@'); at >= 0 {
		name, ref.digest = name[:at], name[at+1:]
	}
	// A colon after the last slash starts the tag; one before it belongs to
	// "host:port".
	if colon := strings.LastIndexByte(name, ':'); colon > strings.LastIndexByte(name, '/') {
		name, ref.tag = name[:colon], name[colon+1:]
	}
	first, rest, found := strings.Cut(name, "/")
	switch {
	case !found:
		ref.repo = "docker.io/library/" + name
	case first == "index.docker.io":
		ref.repo = "docker.io/" + rest
	case first == "localhost", strings.ContainsAny(first, ".:"), strings.ToLower(first) != first:
		ref.repo = name
	default:
		ref.repo = "docker.io/" + name
	}
	if hub, ok := strings.CutPrefix(ref.repo, "docker.io/"); ok && !strings.Contains(hub, "/") {
		ref.repo = "docker.io/library/" + hub
	}
	return ref
}

// String is the fully qualified reference; one without tag or digest means
// "latest" to every runtime, and says so.
func (r reference) String() string {
	s := r.repo
	switch {
	case r.tag != "":
		s += ":" + r.tag
	case r.digest == "":
		s += ":latest"
	}
	if r.digest != "" {
		s += "@" + r.digest
	}
	return s
}

// imageID reports whether configured is the ID of the image rather than a
// name, as after "docker run 284e08721b32".
func imageID(configured, id string) bool {
	hex := strings.TrimPrefix(configured, "sha256:")
	if hex == "" || strings.Trim(hex, "0123456789abcdef") != "" {
		return false
	}
	return strings.HasPrefix(strings.TrimPrefix(id, "sha256:"), hex)
}

// infraImage reports whether an image only holds a pod together.
func infraImage(ref reference) bool {
	base := ref.repo[strings.LastIndexByte(ref.repo, '/')+1:]
	return base == "pause" || strings.HasSuffix(base, "-pause")
}
