// SPDX-License-Identifier: AGPL-3.0-or-later

// Package atomicfile writes a file so a crash leaves either the old content
// or the new, never half of one: temporary file in the same directory, flush,
// rename, then flush the directory.
package atomicfile

import (
	"os"
	"path/filepath"
)

// Write stores data at path with the given permission bits. The temporary
// file is named prefix plus random digits and removed on every failure.
func Write(path string, data []byte, perm os.FileMode, prefix string) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, prefix+"*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Chmod(perm); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	if d, err := os.Open(dir); err == nil { // #nosec G304 -- the directory just written to
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
