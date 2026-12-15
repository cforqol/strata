// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// EncryptionModes are the repository modes strata will create. Only modes
// with client-side encryption are offered except "none", which is for
// repositories on trusted local storage (plan 12).
var EncryptionModes = []string{"repokey-blake2", "repokey", "keyfile-blake2", "keyfile", "authenticated-blake2", "authenticated", "none"}

func drain(r io.Reader) error { _, err := io.Copy(io.Discard, r); return err }

// InitRepo creates the repository with the given encryption mode. Encrypted
// modes need a configured passphrase source (it is passed over fd 3 like
// every other secret). It never overwrites: borg refuses an existing repo.
func (c *Client) InitRepo(ctx context.Context, mode string) error {
	ok := false
	for _, m := range EncryptionModes {
		ok = ok || m == mode
	}
	if !ok {
		return fmt.Errorf("adapter: unsupported encryption mode %q", mode)
	}
	if mode != "none" && c.cfg.Passphrase.empty() {
		return &Error{Kind: KindAuth, Op: "init", ExitCode: -1,
			Msg: "an encrypted repository needs a passphrase source (passphrase_file or passphrase_command)"}
	}
	s := spec{op: "init", sub: "init", flags: []string{"--encryption=" + mode}, pos: []string{c.cfg.Repo}}
	return c.run(ctx, s, drain)
}

// ExportKey writes the repository key to a new file (plan 12: offline key
// export). Borg would silently overwrite an existing file, so the adapter
// refuses it; the file is created by borg with owner-only permissions.
func (c *Client) ExportKey(ctx context.Context, dest string) error {
	if dest == "" || strings.ContainsRune(dest, 0) {
		return errors.New("adapter: invalid key export path")
	}
	if _, err := os.Lstat(dest); err == nil {
		return fmt.Errorf("adapter: %s already exists; choose a new file name", dest)
	}
	s := spec{op: "key-export", sub: "key export", pos: []string{c.cfg.Repo, dest}}
	return c.run(ctx, s, drain)
}
