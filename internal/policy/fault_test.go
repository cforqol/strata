// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"os"
	"path/filepath"
	"testing"
)

// blockedTarget makes a non-empty directory where a file must be renamed, so
// the final rename fails, and a plain file where a directory is needed.
func blockedTarget(t *testing.T, name string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(filepath.Join(p, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStateSaveFailuresLeaveNoTempFiles(t *testing.T) {
	p := blockedTarget(t, "state.json")
	if err := (StateStore{Path: p}).Save(State{Jobs: map[string]JobState{}}); err == nil {
		t.Fatal("rename onto a directory must fail")
	}
	if es, _ := filepath.Glob(filepath.Join(filepath.Dir(p), ".state-*")); len(es) != 0 {
		t.Fatalf("temp files left: %v", es)
	}
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (StateStore{Path: filepath.Join(file, "sub", "state.json")}).Save(State{}); err == nil {
		t.Fatal("a file in place of the directory must fail")
	}
}

func TestWriteUnitsFailures(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, RunUnit+".service", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteUnits(dir, map[string]string{RunUnit + ".service": "x"}); err == nil {
		t.Fatal("rename onto a directory must fail")
	}
	if es, _ := filepath.Glob(filepath.Join(dir, ".unit-*")); len(es) != 0 {
		t.Fatalf("temp files left: %v", es)
	}
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteUnits(filepath.Join(file, "d"), map[string]string{RunUnit + ".service": "x"}); err == nil {
		t.Fatal("unusable directory must fail")
	}
}
