// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"os"
	"path/filepath"
	"testing"
)

func TestUpdateHealsMalformedButNotUnreadableState(t *testing.T) {
	dir := t.TempDir()
	s := StateStore{Path: filepath.Join(dir, "state.json")}
	if err := os.WriteFile(s.Path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(func(st *State) { st.Jobs["a"] = JobState{} }); err != nil {
		t.Fatalf("malformed content must heal: %v", err)
	}
	bad := StateStore{Path: filepath.Join(dir, "dir")}
	if err := os.Mkdir(bad.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := bad.Update(func(*State) {}); err == nil {
		t.Fatal("an unreadable record must not be overwritten")
	}
}
