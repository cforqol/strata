// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	toml "github.com/pelletier/go-toml/v2"
)

// OverlayJob is the tool-owned part of one job: paths added with `strata add`
// and exclusions added with `strata rm` (plan 9.1, 10.1).
type OverlayJob struct {
	Name    string   `toml:"name"`
	Include []string `toml:"include,omitempty"`
	Exclude []string `toml:"exclude,omitempty"`
}

// Overlay is the whole overlay file. It is plain TOML a human can read and
// edit: nothing in it is needed in any other form (docs/adr/0017).
type Overlay struct {
	Jobs []OverlayJob `toml:"job"`
}

const overlayHeader = "# Written by `strata add` and `strata rm`; your own configuration file is never touched.\n" +
	"# Plain text: safe to read and to edit by hand. The previous version is kept as overlay.toml.bak.\n\n"

// Job returns the entry for name, creating it when create is set.
func (o *Overlay) Job(name string, create bool) *OverlayJob {
	for i := range o.Jobs {
		if o.Jobs[i].Name == name {
			return &o.Jobs[i]
		}
	}
	if !create {
		return nil
	}
	o.Jobs = append(o.Jobs, OverlayJob{Name: name})
	return &o.Jobs[len(o.Jobs)-1]
}

// validate rejects entries the loader would refuse, so a bad edit never reaches the file.
func (o *Overlay) validate(path string) error {
	for _, j := range o.Jobs {
		for _, p := range j.Include {
			if p == "" || strings.ContainsRune(p, 0) || (!strings.HasPrefix(p, "/") && p != "~" && !strings.HasPrefix(p, "~/")) {
				return &Error{File: path, Msg: fmt.Sprintf("include %q must be absolute or start with ~/", p)}
			}
		}
		for _, p := range j.Exclude {
			if p == "" || strings.ContainsRune(p, 0) {
				return &Error{File: path, Msg: "exclusion patterns must be non-empty"}
			}
		}
	}
	return nil
}

// prune drops jobs that carry nothing.
func (o *Overlay) prune() {
	kept := o.Jobs[:0]
	for _, j := range o.Jobs {
		if len(j.Include) > 0 || len(j.Exclude) > 0 {
			kept = append(kept, j)
		}
	}
	o.Jobs = kept
}

// ReadOverlay reads the overlay at path; a missing file is an empty overlay.
// An unreadable or invalid file is an error: it is never silently replaced.
func ReadOverlay(path string) (*Overlay, error) {
	src, err := readBounded(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Overlay{}, nil
	}
	if err != nil {
		return nil, &Error{File: path, Msg: "cannot read overlay: " + sanitizeErr(err), Err: err}
	}
	var raw rawOverlay
	if err := decodeStrict(src, path, &raw); err != nil {
		return nil, err
	}
	o := &Overlay{}
	for i, j := range raw.Job {
		if j.Name == nil {
			return nil, &Error{File: path, Msg: fmt.Sprintf("job entry %d has no name", i+1)}
		}
		e := o.Job(*j.Name, true)
		e.Include = append(e.Include, j.Include...)
		e.Exclude = append(e.Exclude, j.Exclude...)
	}
	return o, nil
}

// WriteOverlay stores o at path atomically: the new content is written to a
// temporary file in the same directory, flushed, and renamed into place, so a
// crash leaves either the old or the new file, never half of one. The
// previous version, if any, is kept as path+".bak". An empty overlay removes
// the file (after the backup).
func WriteOverlay(path string, o *Overlay) error {
	o.prune()
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	if old, err := readBounded(path); err == nil {
		if err := writeAtomic(path+".bak", old); err != nil {
			return fmt.Errorf("keep the previous overlay: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return &Error{File: path, Msg: "cannot read overlay: " + sanitizeErr(err), Err: err}
	}
	if len(o.Jobs) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return syncDir(dir)
	}
	body, err := toml.Marshal(o)
	if err != nil {
		return err
	}
	return writeAtomic(path, append([]byte(overlayHeader), body...))
}

func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return syncDir(dir)
}

func syncDir(dir string) error {
	d, err := os.Open(dir) // #nosec G304 -- the tool's own state directory
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	// Some filesystems refuse to sync a directory; the rename already happened.
	_ = d.Sync()
	return nil
}

// EditOverlay runs fn on the current overlay under an exclusive lock and
// stores the result, so two concurrent `strata add` calls never lose an edit.
func EditOverlay(path string, fn func(*Overlay) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	unlock, err := lockFile(path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	o, err := ReadOverlay(path)
	if err != nil {
		return err
	}
	before, _ := toml.Marshal(o)
	if err := fn(o); err != nil {
		return err
	}
	if err := o.validate(path); err != nil {
		return err
	}
	if after, _ := toml.Marshal(o); bytes.Equal(before, after) {
		return nil
	}
	return WriteOverlay(path, o)
}

// NormalizePath expands ~ and returns the cleaned absolute form used for
// includes; relative paths resolve against cwd.
func NormalizePath(p, home, cwd string) (string, error) {
	if p == "" || strings.ContainsRune(p, 0) {
		return "", errors.New("the path is empty or contains a NUL byte")
	}
	e, err := ExpandHome(p, home)
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(e) {
		e = filepath.Join(cwd, e)
	}
	return filepath.Clean(e), nil
}
