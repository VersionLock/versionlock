// Package contracttest gives tests the snapshot API's fixtures.
//
// The repository keeps copies in testdata/contract. With
// VERSIONLOCK_CONTRACTS set to VersionLock's contracts/fixtures folder, as
// VersionLock's own checks run these tests, the fixtures are read from there
// and a copy that differs fails the test: it is out of date.
package contracttest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Read returns an API fixture by its name, such as "error-codes.v1.json".
func Read(t testing.TB, name string) []byte {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	copyPath := filepath.Join(filepath.Dir(here), "..", "..", "testdata", "contract", name)
	local, err := os.ReadFile(copyPath)
	if err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
	dir := os.Getenv("VERSIONLOCK_CONTRACTS")
	if dir == "" {
		return local
	}
	live, err := os.ReadFile(filepath.Join(dir, "api", name))
	if err != nil {
		t.Fatalf("fixture %s in VERSIONLOCK_CONTRACTS: %v", name, err)
	}
	if !bytes.Equal(live, local) {
		t.Errorf("testdata/contract/%s differs from VersionLock's; copy it again", name)
	}
	return live
}

// Decode reads a fixture into v.
func Decode(t testing.TB, name string, v any) {
	t.Helper()
	if err := json.Unmarshal(Read(t, name), v); err != nil {
		t.Fatalf("fixture %s: %v", name, err)
	}
}
