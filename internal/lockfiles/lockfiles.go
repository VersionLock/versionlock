// Package lockfiles finds the files a snapshot sends: those whose names the
// API has a parser for (snapshot-api.md §3.3), and the repository's GitHub
// Actions workflows, which name the actions it uses.
package lockfiles

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// names the API parses by exact base name.
var names = map[string]bool{
	"composer.lock":               true,
	"package-lock.json":           true,
	"npm-shrinkwrap.json":         true,
	"yarn.lock":                   true,
	"pnpm-lock.yaml":              true,
	"bun.lock":                    true,
	"poetry.lock":                 true,
	"Pipfile.lock":                true,
	"uv.lock":                     true,
	"pdm.lock":                    true,
	"pylock.toml":                 true,
	"Gemfile.lock":                true,
	"gems.locked":                 true,
	"go.mod":                      true,
	"Cargo.lock":                  true,
	"pom.xml":                     true,
	"gradle.lockfile":             true,
	"buildscript-gradle.lockfile": true,
	"packages.lock.json":          true,
	"mix.lock":                    true,
	"pubspec.lock":                true,
	"bom.json":                    true,
	"bom.xml":                     true,
}

// Parsed reports whether the API has a parser for a path (relative, with
// "/"). Lockfiles inside node_modules belong to packages, not to the project.
func Parsed(p string) bool {
	if slices.Contains(strings.Split(path.Dir(p), "/"), "node_modules") {
		return false
	}
	b := path.Base(p)
	switch {
	case Workflow(p):
		return true
	case names[b]:
		return true
	case strings.HasPrefix(b, "pylock.") && strings.HasSuffix(b, ".toml"):
		return true
	case strings.Contains(b, "requirements") && strings.HasSuffix(b, ".txt"):
		return true
	case strings.HasSuffix(b, ".pom"):
		return true
	case strings.HasSuffix(b, ".cdx.json"), strings.HasSuffix(b, ".cdx.xml"):
		return true
	case strings.HasSuffix(b, ".spdx"), strings.Contains(b, ".spdx."):
		return true
	}
	return false
}

// Workflow reports whether a path is a GitHub Actions workflow: a YAML file
// directly in a .github/workflows folder.
func Workflow(p string) bool {
	d := path.Dir(p)
	return (d == workflows || strings.HasSuffix(d, "/"+workflows)) &&
		(strings.HasSuffix(p, ".yml") || strings.HasSuffix(p, ".yaml"))
}

// workflows is where GitHub runs workflows from: the root's only.
const workflows = ".github/workflows"

// rootWorkflows lists root/.github/workflows' workflows, relative to root.
func rootWorkflows(root string) []string {
	entries, err := os.ReadDir(filepath.Join(root, filepath.FromSlash(workflows)))
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if p := workflows + "/" + e.Name(); e.Type().IsRegular() && Workflow(p) {
			out = append(out, p)
		}
	}
	return out
}

// skipped folders, wherever they are, when walking.
var skipped = map[string]bool{
	"node_modules":     true,
	"vendor":           true,
	"bower_components": true,
	"__pycache__":      true,
	"venv":             true,
	"testdata":         true,
	"fixtures":         true,
	"__fixtures__":     true,
}

// Find returns the parsed files under root, relative to it with "/", sorted,
// and the root's GitHub Actions workflows after them. Without recursive it
// looks only in root itself, and its .github/workflows. Walking, it skips hidden
// folders, those above, and the folders the root composer.json installs
// packages into (Drupal core, contrib modules and themes, libraries): their
// lockfiles describe how those packages are built, not what the site runs.
func Find(root string, recursive bool) ([]string, error) {
	if !recursive {
		entries, err := os.ReadDir(root)
		if err != nil {
			return nil, err
		}
		var out []string
		for _, e := range entries {
			if e.Type().IsRegular() && Parsed(e.Name()) {
				out = append(out, e.Name())
			}
		}
		return append(out, rootWorkflows(root)...), nil
	}
	installed := installerPaths(root)
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err
			}
			return nil // an unreadable folder is skipped, not fatal
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "." {
				return nil
			}
			name := d.Name()
			if strings.HasPrefix(name, ".") || skipped[name] || installed[rel] {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() && Parsed(rel) {
			out = append(out, rel)
		}
		return nil
	})
	slices.Sort(out)
	return append(out, rootWorkflows(root)...), err
}

// installerPaths reads extra.installer-paths of root/composer.json: each
// key is a folder pattern such as "web/modules/contrib/{$name}". The part
// before the first "{" is a folder that holds installed packages, unless the
// pattern is for custom types only, such as Drupal's
// "web/themes/custom/{$name}": ["type:drupal-custom-theme"]: that folder
// holds the project's own code.
func installerPaths(root string) map[string]bool {
	out := map[string]bool{}
	data, err := os.ReadFile(filepath.Join(root, "composer.json"))
	if err != nil {
		return out
	}
	var c struct {
		Extra struct {
			InstallerPaths map[string]json.RawMessage `json:"installer-paths"`
		} `json:"extra"`
	}
	if json.Unmarshal(data, &c) != nil {
		return out
	}
	for pattern, types := range c.Extra.InstallerPaths {
		if customOnly(types) {
			continue
		}
		dir, _, _ := strings.Cut(pattern, "{")
		dir = strings.Trim(path.Clean("/"+strings.TrimRight(dir, "/")), "/")
		if dir != "" && dir != "." {
			out[dir] = true
		}
	}
	return out
}

// customOnly is whether an installer path takes custom types only
// ("type:…-custom-…").
func customOnly(raw json.RawMessage) bool {
	var types []string
	if json.Unmarshal(raw, &types) != nil || len(types) == 0 {
		return false
	}
	for _, t := range types {
		if !strings.HasPrefix(t, "type:") || !strings.Contains(t, "-custom-") {
			return false
		}
	}
	return true
}

// ErrOutside is a file named outside the root.
var ErrOutside = errors.New("is outside the root folder")

// Rel turns a file the user named into the path the API gets: relative to
// root, with "/".
func Rel(root, file string) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	absFile, err := filepath.Abs(file)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absRoot, absFile)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", ErrOutside
	}
	return filepath.ToSlash(rel), nil
}
