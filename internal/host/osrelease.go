package host

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Product is an endoflife.date product and the version that runs
// (snapshot-api.md §5.3).
type Product struct {
	Product string `json:"product"`
	Version string `json:"version"`
}

// osProducts maps os-release's ID to endoflife.date's slug (snapshot-api.md
// §5.3, a host's platform).
var osProducts = map[string]string{
	"debian":        "debian",
	"ubuntu":        "ubuntu",
	"rhel":          "rhel",
	"rocky":         "rocky-linux",
	"almalinux":     "almalinux",
	"alpine":        "alpine-linux",
	"fedora":        "fedora",
	"centos":        "centos-stream",
	"ol":            "oracle-linux",
	"amzn":          "amazon-linux",
	"opensuse-leap": "opensuse",
	"sles":          "sles",
	"linuxmint":     "linuxmint",
	"freebsd":       "freebsd",
}

// slug is the pattern of a product (snapshot-api.md §5.3).
var slug = regexp.MustCompile(`^[a-z0-9-]{1,64}$`)

// maxVersion is the longest version the API takes for a product.
const maxVersion = 64

// OS says which operating system os-release describes, as the product a
// host's platform is. debianVersion is the first line of /etc/debian_version,
// which only Debian believes. ok is false when nothing tells.
func OS(rel map[string]string, debianVersion string) (Product, bool) {
	id := strings.ToLower(strings.TrimSpace(rel["ID"]))
	product, known := osProducts[id]
	if !known {
		product = id // another system is sent as it is, when it is a slug
	}
	if !slug.MatchString(product) {
		return Product{}, false
	}
	version := osVersion(rel, debianVersion)
	if id == "freebsd" {
		// 14.3-RELEASE-p7 is 14.3: endoflife.date's cycles stop there.
		version, _, _ = strings.Cut(version, "-")
	}
	version = strings.TrimSpace(version)
	if version == "" || len(version) > maxVersion {
		return Product{}, false
	}
	return Product{Product: product, Version: version}, true
}

// osVersion picks the most exact version the system states about itself.
// Ported from upkeep's host collector.
func osVersion(rel map[string]string, debianVersion string) string {
	switch {
	// os-release says "12" on Debian and cannot tell 12.2 from 12.8;
	// /etc/debian_version can. Ubuntu ships that file too, naming the Debian
	// release it branched from ("trixie/sid"), so it is believed on Debian
	// only.
	case rel["ID"] == "debian" && debianVersion != "" && (isNumber(debianVersion) || rel["VERSION_ID"] == ""):
		return debianVersion // testing has no VERSION_ID: "forky/sid" is all there is
	// FreeBSD keeps the patch level in VERSION ("14.3-RELEASE-p7") and cuts it
	// from VERSION_ID.
	case rel["ID"] == "freebsd" && rel["VERSION"] != "":
		return rel["VERSION"]
	case rel["VERSION_ID"] != "":
		return rel["VERSION_ID"]
	}
	return rel["VERSION"]
}

func isNumber(s string) bool { return s != "" && s[0] >= '0' && s[0] <= '9' }

// ReadOSRelease returns the variables of os-release(5) under root ("" is the
// real machine). /usr/lib/os-release is the fallback the specification
// names. A machine with neither gives an empty map.
func ReadOSRelease(root string) map[string]string {
	for _, p := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		b, err := os.ReadFile(filepath.Join(root, p))
		if err != nil {
			continue
		}
		return ParseOSRelease(b)
	}
	return map[string]string{}
}

// ParseOSRelease reads the variables of an os-release file.
func ParseOSRelease(b []byte) map[string]string {
	out := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			out[k] = unquote(v)
		}
	}
	return out
}

// unquote removes the shell quoting os-release allows: quotes around the
// value, and inside double quotes a backslash before the few characters that
// need one.
func unquote(v string) string {
	v = strings.TrimSpace(v)
	if len(v) < 2 {
		return v
	}
	switch {
	case v[0] == '\'' && v[len(v)-1] == '\'':
		return v[1 : len(v)-1]
	case v[0] == '"' && v[len(v)-1] == '"':
		return strings.NewReplacer(`\"`, `"`, `\$`, `$`, "\\`", "`", `\\`, `\`).Replace(v[1 : len(v)-1])
	}
	return v
}

// firstLine returns the first line of a file, trimmed, or "" when there is
// no file.
func firstLine(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(line)
}
