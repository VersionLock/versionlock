package host

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// machine is a fake machine: files under a temporary root, executables that
// are empty files, and the answers each command gives.
type machine struct {
	t       *testing.T
	sys     *System
	answers map[string]string // by the command's path and first argument
	ran     []Command
}

func newMachine(t *testing.T, files map[string]string, answers map[string]string) *machine {
	t.Helper()
	m := &machine{t: t, answers: answers}
	root := t.TempDir()
	for p, content := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if target, ok := strings.CutPrefix(content, "->"); ok {
			if err := os.Symlink(target, full); err != nil {
				t.Fatal(err)
			}
			continue
		}
		mode := os.FileMode(0o644)
		if strings.Contains(p, "bin/") || strings.Contains(p, "libexec/") {
			mode = 0o755
		}
		if err := os.WriteFile(full, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	m.sys = &System{Root: root, Run: m.run}
	return m
}

func (m *machine) run(_ context.Context, c Command) (Output, error) {
	m.ran = append(m.ran, c)
	key := c.Path
	if len(c.Args) > 0 {
		key += " " + c.Args[0]
	}
	out, ok := m.answers[key]
	if !ok {
		return Output{}, errors.New("no such command in the test: " + key)
	}
	return Output{Stdout: out}, nil
}

func TestOS(t *testing.T) {
	for _, c := range []struct {
		name, release, debianVersion string
		want                         Product
		ok                           bool
	}{
		{"debian point release", "ID=debian\nVERSION_ID=\"12\"\n", "12.8", Product{"debian", "12.8"}, true},
		{"debian without the file", "ID=debian\nVERSION_ID=\"12\"\n", "", Product{"debian", "12"}, true},
		{"ubuntu ignores debian_version", "ID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION=\"24.04.1 LTS (Noble Numbat)\"\n", "trixie/sid", Product{"ubuntu", "24.04"}, true},
		{"rocky", "ID=\"rocky\"\nVERSION_ID=\"9.5\"\n", "", Product{"rocky-linux", "9.5"}, true},
		{"almalinux", "ID=\"almalinux\"\nVERSION_ID=\"9.5\"\n", "", Product{"almalinux", "9.5"}, true},
		{"alpine", "ID=alpine\nVERSION_ID=3.20.3\n", "", Product{"alpine-linux", "3.20.3"}, true},
		{"centos stream", "ID=\"centos\"\nVERSION_ID=\"9\"\n", "", Product{"centos-stream", "9"}, true},
		{"amazon linux", "ID=\"amzn\"\nVERSION_ID=\"2023\"\n", "", Product{"amazon-linux", "2023"}, true},
		{"oracle linux", "ID=\"ol\"\nVERSION_ID=\"9.4\"\n", "", Product{"oracle-linux", "9.4"}, true},
		{"opensuse leap", "ID=\"opensuse-leap\"\nVERSION_ID=\"15.6\"\n", "", Product{"opensuse", "15.6"}, true},
		{"freebsd patch level", "ID=freebsd\nVERSION=\"14.3-RELEASE-p7\"\nVERSION_ID=\"14.3\"\n", "", Product{"freebsd", "14.3"}, true},
		{"another system as it is", "ID=pop\nVERSION_ID=\"22.04\"\n", "", Product{"pop", "22.04"}, true},
		{"an ID that is no slug", "ID=my_os\nVERSION_ID=1\n", "", Product{}, false},
		{"no version", "ID=arch\nBUILD_ID=rolling\n", "", Product{}, false},
		{"nothing", "", "", Product{}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, ok := OS(ParseOSRelease([]byte(c.release)), c.debianVersion)
			if ok != c.ok || got != c.want {
				t.Errorf("OS() = %v, %v; want %v, %v", got, ok, c.want, c.ok)
			}
		})
	}
}

func TestParseOSReleaseUnquotes(t *testing.T) {
	got := ParseOSRelease([]byte("# comment\nNAME=\"Debian \\\"GNU\\\"/Linux\"\nID='debian'\n\nVERSION_ID=12\n"))
	want := map[string]string{"NAME": `Debian "GNU"/Linux`, "ID": "debian", "VERSION_ID": "12"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestEcosystem(t *testing.T) {
	for _, c := range []struct{ release, want string }{
		{"ID=debian\nVERSION_ID=\"12\"\n", "Debian:12"},
		{"ID=ubuntu\nVERSION_ID=\"24.04\"\nVERSION=\"24.04.1 LTS (Noble Numbat)\"\n", "Ubuntu:24.04:LTS"},
		{"ID=ubuntu\nVERSION_ID=\"24.10\"\nVERSION=\"24.10 (Oracular Oriole)\"\n", "Ubuntu:24.10"},
		{"ID=alpine\nVERSION_ID=3.20.3\n", "Alpine:v3.20"},
		{"ID=alpine\nVERSION_ID=3.21.0_alpha20240807\n", "Alpine:v3.21"},
		{"ID=\"rocky\"\nVERSION_ID=\"9.5\"\n", "Rocky Linux:9"},
		{"ID=\"almalinux\"\nVERSION_ID=\"8.10\"\n", "AlmaLinux:8"},
	} {
		got, err := Ecosystem(ParseOSRelease([]byte(c.release)))
		if err != nil || got != c.want {
			t.Errorf("Ecosystem(%q) = %q, %v; want %q", c.release, got, err, c.want)
		}
	}
	for _, release := range []string{
		"ID=fedora\nVERSION_ID=41\n",
		"ID=rhel\nVERSION_ID=9.5\n",
		"ID=freebsd\nVERSION_ID=14.3\n",
		"ID=debian\n", // testing: no release to match against
		"ID=alpine\nVERSION_ID=edge\n",
	} {
		if got, err := Ecosystem(ParseOSRelease([]byte(release))); !errors.Is(err, ErrNoEcosystem) {
			t.Errorf("Ecosystem(%q) = %q, %v; want ErrNoEcosystem", release, got, err)
		}
	}
}

func TestPackagesDebianBySourcePackage(t *testing.T) {
	m := newMachine(t, map[string]string{
		"/etc/os-release":     "ID=debian\nVERSION_ID=\"12\"\n",
		"/usr/bin/dpkg-query": "",
	}, map[string]string{
		"/usr/bin/dpkg-query -W": "openssl\t3.0.15-1~deb12u1\tii \n" +
			"openssl\t3.0.15-1~deb12u1\tii \n" + // libssl3, from the same source
			"openssh\t1:9.2p1-2+deb12u3\tii \n" +
			"glibc\t2.36-9+deb12u9\tii \n" +
			"removed\t1.0-1\trc \n" + // configuration files only
			"broken\n",
	})
	got, err := Packages(context.Background(), m.sys, ReadOSRelease(m.sys.Root))
	if err != nil {
		t.Fatal(err)
	}
	want := []Package{
		{Ecosystem: "Debian:12", Name: "glibc", Version: "2.36-9+deb12u9"},
		{Ecosystem: "Debian:12", Name: "openssh", Version: "1:9.2p1-2+deb12u3"},
		{Ecosystem: "Debian:12", Name: "openssl", Version: "3.0.15-1~deb12u1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if args := m.ran[0].Args; !slices.Contains(args, `${source:Package}\t${source:Version}\t${db:Status-Abbrev}\n`) {
		t.Errorf("dpkg-query was asked %v", args)
	}
}

func TestPackagesAlpineByOrigin(t *testing.T) {
	m := newMachine(t, map[string]string{
		"/etc/os-release": "ID=alpine\nVERSION_ID=3.20.3\n",
		"/lib/apk/db/installed": "C:Q1abc=\nP:libcrypto3\nV:3.3.2-r1\no:openssl\n\n" +
			"P:libssl3\nV:3.3.2-r1\no:openssl\n\n" +
			"P:busybox\nV:1.36.1-r29\n",
	}, nil)
	got, err := Packages(context.Background(), m.sys, ReadOSRelease(m.sys.Root))
	if err != nil {
		t.Fatal(err)
	}
	want := []Package{
		{Ecosystem: "Alpine:v3.20", Name: "busybox", Version: "1.36.1-r29"},
		{Ecosystem: "Alpine:v3.20", Name: "openssl", Version: "3.3.2-r1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestPackagesRockyByBinaryPackage(t *testing.T) {
	m := newMachine(t, map[string]string{
		"/etc/os-release": "ID=\"rocky\"\nVERSION_ID=\"9.5\"\n",
		"/usr/bin/rpm":    "",
	}, map[string]string{
		"/usr/bin/rpm -qa": "openssl\t1:3.2.2-6.el9_5\nbash\t5.1.8-9.el9\ngpg-pubkey\t350d275d-6279464b\nkernel\t0:5.14.0-503.14.1.el9_5\n",
	})
	got, err := Packages(context.Background(), m.sys, ReadOSRelease(m.sys.Root))
	if err != nil {
		t.Fatal(err)
	}
	want := []Package{
		{Ecosystem: "Rocky Linux:9", Name: "bash", Version: "5.1.8-9.el9"},
		{Ecosystem: "Rocky Linux:9", Name: "kernel", Version: "5.14.0-503.14.1.el9_5"},
		{Ecosystem: "Rocky Linux:9", Name: "openssl", Version: "1:3.2.2-6.el9_5"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestParseApkKeepsTheLastPackage(t *testing.T) {
	got, err := parseApk(bufio.NewScanner(strings.NewReader("P:musl\nV:1.2.5-r0\n")))
	if err != nil || !reflect.DeepEqual(got, [][2]string{{"musl", "1.2.5-r0"}}) {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestInstalled(t *testing.T) {
	m := newMachine(t, map[string]string{
		"/usr/bin/php8.3":                     "",
		"/usr/bin/php7.4":                     "",
		"/usr/bin/php":                        "->php8.3", // the same PHP, asked once
		"/usr/sbin/nginx":                     "",
		"/usr/sbin/mariadbd":                  "",
		"/usr/lib/postgresql/16/bin/postgres": "",
		"/usr/bin/node":                       "",
		"/usr/bin/python3":                    "",
		"/usr/bin/redis-server":               "",
	}, map[string]string{
		"/usr/bin/php8.3 -v":                            "PHP 8.3.14 (cli) (built: Nov 25 2024 18:23:35) (NTS)\nCopyright (c) The PHP Group\n",
		"/usr/bin/php7.4 -v":                            "PHP 7.4.33 (cli) (built: Nov  8 2022 11:33:53) ( NTS )\n",
		"/usr/sbin/nginx -v":                            "nginx version: nginx/1.22.1\n",
		"/usr/sbin/mariadbd --version":                  "/usr/sbin/mariadbd  Ver 10.11.6-MariaDB-0+deb12u1 for debian-linux-gnu on x86_64 (Debian 12)\n",
		"/usr/lib/postgresql/16/bin/postgres --version": "postgres (PostgreSQL) 16.6 (Debian 16.6-1.pgdg120+1)\n",
		"/usr/bin/node --version":                       "v20.18.1\n",
		"/usr/bin/python3 --version":                    "Python 3.11.2\n",
		"/usr/bin/redis-server --version":               "Redis server v=7.0.15 sha=00000000:0 malloc=jemalloc-5.3.0 bits=64 build=1\n",
	})
	got := Installed(context.Background(), m.sys)
	want := []Service{
		{Name: "php7.4", Kind: KindInstalled, Product: "php", Version: "7.4.33"},
		{Name: "php8.3", Kind: KindInstalled, Product: "php", Version: "8.3.14"},
		{Name: "postgresql-16", Kind: KindInstalled, Product: "postgresql", Version: "16.6"},
		{Name: "nginx", Kind: KindInstalled, Product: "nginx", Version: "1.22.1"},
		{Name: "mariadb", Kind: KindInstalled, Product: "mariadb", Version: "10.11.6"},
		{Name: "redis", Kind: KindInstalled, Product: "redis", Version: "7.0.15"},
		{Name: "node", Kind: KindInstalled, Product: "nodejs", Version: "20.18.1"},
		{Name: "python3", Kind: KindInstalled, Product: "python", Version: "3.11.2"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	for _, c := range m.ran {
		if c.Path == "/usr/bin/php" {
			t.Error("php was asked although it is php8.3")
		}
	}
}

func TestInstalledTellsMySQLFromMariaDB(t *testing.T) {
	m := newMachine(t, map[string]string{"/usr/libexec/mysqld": ""}, map[string]string{
		"/usr/libexec/mysqld --version": "/usr/libexec/mysqld  Ver 8.0.40 for Linux on x86_64 (Source distribution)\n",
	})
	got := Installed(context.Background(), m.sys)
	want := []Service{{Name: "mysql", Kind: KindInstalled, Product: "mysql", Version: "8.0.40"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestInstalledSkipsWhatDoesNotAnswer(t *testing.T) {
	m := newMachine(t, map[string]string{"/usr/sbin/nginx": "", "/usr/bin/php": ""}, map[string]string{
		"/usr/bin/php -v": "Segmentation fault\n",
	})
	if got := Installed(context.Background(), m.sys); len(got) != 0 {
		t.Errorf("got %+v", got)
	}
}

func TestCollectNeedsTheOperatingSystem(t *testing.T) {
	m := newMachine(t, map[string]string{}, nil)
	if _, err := Collect(context.Background(), m.sys, Options{}); err == nil {
		t.Error("a machine without os-release was collected")
	}
}

func TestCollectWithoutAnEcosystemSendsEndOfLifeOnly(t *testing.T) {
	m := newMachine(t, map[string]string{
		"/etc/os-release": "ID=freebsd\nVERSION=\"14.3-RELEASE-p7\"\nVERSION_ID=\"14.3\"\n",
		"/usr/sbin/nginx": "",
	}, map[string]string{"/usr/sbin/nginx -v": "nginx version: nginx/1.26.2\n"})
	snap, err := Collect(context.Background(), m.sys, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if snap.Platform != (Product{"freebsd", "14.3"}) || len(snap.Packages) != 0 || len(snap.Services) != 1 {
		t.Errorf("got %+v", snap)
	}
	if len(snap.Notes) != 1 || !strings.Contains(snap.Notes[0], "only its end of life") {
		t.Errorf("notes: %v", snap.Notes)
	}
	if snap.Packages == nil || snap.Services == nil {
		t.Error("empty lists must be sent as [], not null")
	}
}

func TestCollectKeepsPackagesWhenThePackageManagerFails(t *testing.T) {
	m := newMachine(t, map[string]string{"/etc/os-release": "ID=debian\nVERSION_ID=12\n"}, nil)
	snap, err := Collect(context.Background(), m.sys, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Notes) != 1 || !strings.Contains(snap.Notes[0], "dpkg-query is not installed") {
		t.Errorf("notes: %v", snap.Notes)
	}
}
