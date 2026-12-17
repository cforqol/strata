// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"os"
	"path/filepath"
)

// checkTrusted refuses a configuration file that others can write or that
// belongs to another user. A missing file is left to the normal read error.
func checkTrusted(path string) error {
	st, err := os.Stat(path)
	if err != nil {
		return nil
	}
	if st.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("the configuration file is writable by group or others (mode %04o); it can run commands, so run: chmod go-w %s", st.Mode().Perm(), path)
	}
	if !ownedByCurrentUser(st) {
		return fmt.Errorf("the configuration file belongs to another user; it can run commands, so only your own file is used")
	}
	return nil
}

// dirWarning reports a folder others can write to (without the sticky bit):
// they could swap the file. Only a warning, since a group-writable home
// folder is common with user-private groups.
func dirWarning(path string) string {
	dir := filepath.Dir(path)
	ds, err := os.Stat(dir)
	if err != nil || !ds.IsDir() {
		return ""
	}
	if ds.Mode().Perm()&0o022 != 0 && ds.Mode()&os.ModeSticky == 0 {
		return fmt.Sprintf("the folder %s is writable by group or others (mode %04o), so the file could be replaced; consider: chmod go-w %s", dir, ds.Mode().Perm(), dir)
	}
	return ""
}
