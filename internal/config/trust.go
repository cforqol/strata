// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"os"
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
