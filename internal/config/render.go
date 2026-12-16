// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// InitInput is what `strata init` knows when it writes the file once.
type InitInput struct {
	Host, User     string
	Port           int
	RepoPath       string
	PassphraseFile string
	Protect        []string // paths for the first job, "home"
	// AppendOnly is the explicit history choice of plan 9.4.
	AppendOnly bool
}

// quote renders s as a TOML basic string.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// Render returns the commented configuration text for in. Callers should pass
// the result through Parse to validate it before writing.
func Render(in InitInput) string {
	var b strings.Builder
	b.WriteString("# strata configuration. Written once by `strata init`; strata never rewrites it.\n")
	b.WriteString("# Edit freely. Changes made by `strata add` and `strata rm` live in a separate overlay file.\n\n")
	b.WriteString("[destination]\n")
	if in.Host != "" {
		fmt.Fprintf(&b, "host = %s\nuser = %s\n", quote(in.Host), quote(in.User))
		if in.Port != 0 {
			fmt.Fprintf(&b, "port = %d\n", in.Port)
		}
	}
	fmt.Fprintf(&b, "repo_path = %s\n", quote(in.RepoPath))
	if in.PassphraseFile != "" {
		fmt.Fprintf(&b, "passphrase_file = %s   # mode 0600; or use passphrase_command = [\"pass\", \"show\", \"borg\"]\n", quote(in.PassphraseFile))
	} else {
		b.WriteString("# passphrase_file = \"~/.config/strata/passphrase\"   # mode 0600, or passphrase_command = [...]\n")
	}
	b.WriteString("# History protection (plan 9.4): true means the server refuses deletions, so a compromised client cannot destroy\n")
	b.WriteString("# history, and purging a path from history is unavailable. false allows `strata purge`.\n")
	fmt.Fprintf(&b, "append_only = %v\n", in.AppendOnly)
	b.WriteString("# storage_admin = \"root@nas.lan\"   # ssh target that manages the dataset (safety snapshots)\n")
	b.WriteString("# hardware_addr = \"aa:bb:cc:dd:ee:ff\"   # wake-on-LAN\n# broadcast = \"192.168.1.255\"\n# wake_timeout = \"180s\"\n# wake_relay = \"always-on-host.lan\"\n")
	b.WriteString("# dataset = \"tank/backups\"   # for safety snapshots before purge\n\n")
	b.WriteString("# [index]\n# path = \"~/.local/state/strata/index.sqlite\"\n# auto_update = true\n\n")
	if len(in.Protect) > 0 {
		b.WriteString("[[job]]\nname = \"home\"\npaths = [")
		for i, p := range in.Protect {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(quote(p))
		}
		b.WriteString("]\n# exclude = [\"*.tmp\"]   # added to the standard exclusions\n")
		fmt.Fprintf(&b, "# retention = %s\n# compression = %s\n", quote(DefaultRetention), quote(DefaultCompression))
	} else {
		b.WriteString("# [[job]]\n# name = \"home\"\n# paths = [\"~/Documents\"]\n")
	}
	return b.String()
}

// ErrExists is returned by WriteNew when the file is already there.
var ErrExists = errors.New("configuration file already exists")

// WriteNew creates path (and its directory) with owner-only permissions and
// refuses to overwrite: the configuration is written once, never again.
func WriteNew(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // #nosec G304 -- user-chosen config path
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("%w: %s", ErrExists, path)
	}
	if err != nil {
		return err
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return err
	}
	return f.Close()
}
