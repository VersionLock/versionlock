package host

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCleanVersion(t *testing.T) {
	for in, want := range map[string]string{
		"1:10.6.20+maria~ubu2204": "10.6.20",
		"16.6-1.pgdg120+1":        "16.6",
		"8.3.14":                  "8.3.14",
		"v2.8.4":                  "2.8.4",
		"jdk-21.0.5+11":           "21.0.5",
		"8.3-fpm-alpine":          "8.3",
		"16-alpine":               "16",
		"latest":                  "",
		"lts":                     "",
		"":                        "",
	} {
		if got := cleanVersion(in); got != want {
			t.Errorf("cleanVersion(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFromEnvReadsOnlyVersions(t *testing.T) {
	got := fromEnv([]string{
		"PATH=/usr/local/sbin:/usr/local/bin",
		"MARIADB_VERSION=1:10.6.20+maria~ubu2204",
		"MARIADB_ROOT_PASSWORD=not-for-anyone",
		"PHP_VERSION=8.3.14",
		"PHP_SHA256=abc",
		"DRUPAL_VERSION=11.1.0",
		"JAVA_VERSION=21.0.5", // not Temurin's
		"SECRET_VERSION=1.0",  // not a variable an image is known to set
	})
	want := map[string]string{"mariadb": "10.6.20", "php": "8.3.14", "drupal": "11.1.0"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestContainerServices(t *testing.T) {
	got := ContainerServices([]Running{
		{
			Name:      "db",
			Image:     "docker.io/library/mariadb:10.6",
			Products:  map[string]string{"mariadb": "10.6.20"},
			OSRelease: map[string]string{"ID": "ubuntu", "VERSION_ID": "22.04"},
		},
		{
			Name:          "proxy",
			Image:         "docker.io/library/traefik:v3.2", // no version variable: the tag tells
			OSRelease:     map[string]string{"ID": "debian", "VERSION_ID": "12"},
			DebianVersion: "12.8",
		},
		{
			Name:  "app",
			Image: "registry.example.com/team/app:2024-12", // unknown image, no OS read
		},
	})
	img := func(s string) *string { return &s }
	want := []Service{
		{Name: "db", Kind: KindContainer, Product: "mariadb", Version: "10.6.20", Image: img("docker.io/library/mariadb:10.6")},
		{Name: "db", Kind: KindContainer, Product: "ubuntu", Version: "22.04", Image: img("docker.io/library/mariadb:10.6")},
		{Name: "proxy", Kind: KindContainer, Product: "traefik", Version: "3.2", Image: img("docker.io/library/traefik:v3.2")},
		{Name: "proxy", Kind: KindContainer, Product: "debian", Version: "12.8", Image: img("docker.io/library/traefik:v3.2")},
	}
	if !reflect.DeepEqual(got, want) {
		gj, _ := json.Marshal(got)
		wj, _ := json.Marshal(want)
		t.Errorf("got  %s\nwant %s", gj, wj)
	}
}

func TestParseReference(t *testing.T) {
	for in, want := range map[string]string{
		"redis":                              "docker.io/library/redis:latest",
		"mariadb:10.6":                       "docker.io/library/mariadb:10.6",
		"gitea/gitea:1.23.6":                 "docker.io/gitea/gitea:1.23.6",
		"index.docker.io/library/nginx:1.27": "docker.io/library/nginx:1.27",
		"localhost:5000/app:1":               "localhost:5000/app:1",
		"ghcr.io/org/app@sha256:0123":        "ghcr.io/org/app@sha256:0123",
		"quay.io/podman/stable:v5.3":         "quay.io/podman/stable:v5.3",
	} {
		if got := parseReference(in).String(); got != want {
			t.Errorf("parseReference(%q) = %q, want %q", in, got, want)
		}
	}
}

// fakeRuntime answers Docker's API on a unix socket.
func fakeRuntime(t *testing.T, files map[string][]byte) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "vl-sock") // t.TempDir() can be too long for a socket's path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	socket := filepath.Join(dir, "docker.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /containers/json", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`[
			{"Id":"aaa","Names":["/db"],"Image":"mariadb:10.6","State":"running"},
			{"Id":"bbb","Names":["/old"],"Image":"redis:7","State":"exited"},
			{"Id":"ccc","Names":["/pod-infra"],"Image":"localhost/podman-pause:5.4","State":"running"}
		]`))
	})
	mux.HandleFunc("GET /containers/aaa/json", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"Name":"/db","Image":"sha256:feed","Config":{"Image":"mariadb:10.6","Env":[
			"MARIADB_ROOT_PASSWORD=hunter2",
			"MARIADB_VERSION=1:10.6.20+maria~ubu2204",
			"GOSU_VERSION=1.17"
		]}}`))
	})
	mux.HandleFunc("GET /containers/aaa/archive", func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Query().Get("path")
		content, ok := files[p]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"message":"Could not find the file"}`))
			return
		}
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		if target, link := strings.CutPrefix(string(content), "->"); link {
			tw.WriteHeader(&tar.Header{Name: filepath.Base(p), Typeflag: tar.TypeSymlink, Linkname: target})
		} else {
			tw.WriteHeader(&tar.Header{Name: filepath.Base(p), Typeflag: tar.TypeReg, Size: int64(len(content)), Mode: 0o644})
			tw.Write(content)
		}
		tw.Close()
		w.Header().Set("Content-Type", "application/x-tar")
		w.Write(buf.Bytes())
	})
	srv := &http.Server{Handler: mux}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return socket
}

func TestContainers(t *testing.T) {
	socket := fakeRuntime(t, map[string][]byte{
		"/etc/os-release":     []byte("->../usr/lib/os-release"),
		"/usr/lib/os-release": []byte("NAME=\"Ubuntu\"\nID=ubuntu\nVERSION_ID=\"22.04\"\n"),
	})
	got, errs := Containers(context.Background(), []string{socket, socket, "/nonexistent/docker.sock"}, false)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
	want := []Running{{
		Name:      "db",
		Image:     "docker.io/library/mariadb:10.6",
		Products:  map[string]string{"mariadb": "10.6.20"},
		OSRelease: map[string]string{"NAME": "Ubuntu", "ID": "ubuntu", "VERSION_ID": "22.04"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	b, _ := json.Marshal(ContainerServices(got))
	if strings.Contains(string(b), "hunter2") || strings.Contains(string(b), "PASSWORD") {
		t.Errorf("a variable that is no version came through: %s", b)
	}
}

func TestContainersNamedSocketMissing(t *testing.T) {
	_, errs := Containers(context.Background(), []string{"/nonexistent/docker.sock"}, true)
	if len(errs) != 1 {
		t.Errorf("errors: %v", errs)
	}
}
