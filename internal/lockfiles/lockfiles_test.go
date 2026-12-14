package lockfiles

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/VersionLock/versionlock/internal/contracttest"
)

// The worker's tests check its parser choice against the same fixture.
func TestParsedAgreesWithTheContract(t *testing.T) {
	var fx struct {
		Cases []struct {
			Path   string  `json:"path"`
			Parser *string `json:"parser"`
		} `json:"cases"`
	}
	contracttest.Decode(t, "parsers.v1.json", &fx)
	if len(fx.Cases) < 30 {
		t.Fatalf("%d cases", len(fx.Cases))
	}
	for _, c := range fx.Cases {
		if got := Parsed(c.Path); got != (c.Parser != nil) {
			t.Errorf("%s: Parsed = %v, the worker's parser is %v", c.Path, got, c.Parser)
		}
	}
}

func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for p, content := range files {
		full := filepath.Join(root, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestFindSkipsWhatThePackagesBringAlong(t *testing.T) {
	root := tree(t, map[string]string{
		"composer.json": `{"extra": {"installer-paths": {
			"web/core": ["type:drupal-core"],
			"web/modules/contrib/{$name}": ["type:drupal-module"],
			"web/libraries/{$name}": ["type:drupal-library"],
			"web/modules/custom/{$name}": ["type:drupal-custom-module"],
			"web/themes/custom/{$name}": ["type:drupal-custom-theme"]
		}}}`,
		"composer.lock":         "{}",
		"README.md":             "",
		"web/core/yarn.lock":    "",
		"web/core/package.json": "",
		"web/modules/contrib/webform/package-lock.json":   "",
		"web/libraries/chart/package-lock.json":           "",
		"web/themes/custom/site/package-lock.json":        "",
		"web/themes/custom/site/node_modules/x/yarn.lock": "",
		"vendor/acme/lib/composer.lock":                   "",
		".ddev/composer.lock":                             "",
		"tests/fixtures/composer.lock":                    "",
		"tools/go.mod":                                    "",
	})
	got, err := Find(root, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"composer.lock", "tools/go.mod", "web/themes/custom/site/package-lock.json"}
	if !slices.Equal(got, want) {
		t.Fatalf("recursive: %v, want %v", got, want)
	}
	got, err = Find(root, false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"composer.lock"}) {
		t.Fatalf("root only: %v", got)
	}
}

func TestTheRootsWorkflowsAreFoundEitherWay(t *testing.T) {
	root := tree(t, map[string]string{
		"composer.lock":                       "{}",
		"app/package-lock.json":               "{}",
		".github/workflows/test.yml":          "",
		".github/workflows/deploy.yaml":       "",
		".github/workflows/scripts/build.yml": "",
		".github/dependabot.yml":              "",
		"app/.github/workflows/ci.yml":        "",
	})
	for recursive, want := range map[bool][]string{
		false: {"composer.lock", ".github/workflows/deploy.yaml", ".github/workflows/test.yml"},
		true:  {"app/package-lock.json", "composer.lock", ".github/workflows/deploy.yaml", ".github/workflows/test.yml"},
	} {
		got, err := Find(root, recursive)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(got, want) {
			t.Errorf("recursive %v: %v", recursive, got)
		}
	}
}

func TestRel(t *testing.T) {
	root := tree(t, map[string]string{"app/composer.lock": ""})
	got, err := Rel(root, filepath.Join(root, "app", "composer.lock"))
	if err != nil || got != "app/composer.lock" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := Rel(filepath.Join(root, "app"), filepath.Join(root, "other.lock")); !errors.Is(err, ErrOutside) {
		t.Fatalf("outside: %v", err)
	}
}
