// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/cforqol/strata/internal/core"
)

// restoreInto extracts node into a fresh temporary directory next to final and
// renames the result into place, so a failed or interrupted restore never
// leaves a half-written final path and nothing existing is overwritten.
func (a *App) restoreInto(ctx context.Context, b Backend, sn core.Snapshot, node core.Node, final string) (warnings bool, err error) {
	if exists(final) {
		return false, fmt.Errorf("%s already exists; strata never overwrites, choose another destination", final)
	}
	parent := filepath.Dir(final)
	if st, err := os.Stat(parent); err != nil || !st.IsDir() {
		return false, fmt.Errorf("destination folder %s does not exist", parent)
	}
	tmp, err := os.MkdirTemp(parent, ".strata-restore-*")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	warnings, err = b.Restore(ctx, sn.Name, node.Path, tmp)
	if err != nil {
		return false, err
	}
	got := filepath.Join(tmp, node.Name)
	if !exists(got) {
		return false, fmt.Errorf("borg restored nothing for /%s; the snapshot may not contain it", node.Path)
	}
	fellBack, err := moveIntoPlace(got, final)
	if fellBack && a.Err != nil {
		_, _ = fmt.Fprintln(a.Err, "strata: warning: this filesystem cannot refuse to replace a file atomically; the no-overwrite check is best effort here")
	}
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, fmt.Errorf("%s already exists; strata never overwrites, choose another destination", final)
		}
		return false, err
	}
	return warnings, nil
}

// moveIntoPlace is renameNoReplace; a variable so tests can simulate a filesystem without it.
var moveIntoPlace = renameNoReplace

// get copies a file or folder out of a snapshot to DEST. When DEST is an
// existing directory the item is placed inside it under its own name.
func (a *App) get(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("get", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	sel := fs.String("s", "", "snapshot selector")
	if err := fs.Parse(args); err != nil || fs.NArg() != 2 {
		_, _ = fmt.Fprintln(a.Err, "usage: strata get [-s SEL] PATH DEST")
		return ExitConfig
	}
	p, dest := fs.Arg(0), fs.Arg(1)
	sn, err := core.SelectSnapshot(ctx, b, *sel, a.selectorEnv())
	if err != nil {
		return a.failCode(err)
	}
	node, err := b.Resolve(ctx, sn.Name, p)
	if err != nil {
		return a.lookupFailure(ctx, b, sn, p, err)
	}
	if node.Path == "" {
		a.fail(errors.New("name a file or folder inside the snapshot, for example /home/you/Documents"))
		return ExitConfig
	}
	final := dest
	if st, err := os.Stat(dest); err == nil && st.IsDir() {
		final = filepath.Join(dest, node.Name)
	}
	warn, err := a.restoreInto(ctx, b, sn, node, final)
	if err != nil {
		return a.failCode(err)
	}
	code := ExitOK
	if warn {
		_, _ = fmt.Fprintln(a.Err, "warning: some attributes could not be restored exactly; the content is complete")
		code = ExitPartial
	}
	if a.json {
		if c := a.emitJSON("get", map[string]any{"snapshot": jsonSnap(sn), "path": node.Path, "kind": string(node.Kind),
			"destination": final, "warnings": warn, "exit_code": code}); c != ExitOK {
			return c
		}
		return code
	}
	_, _ = fmt.Fprintf(a.Out, "Restored /%s from snapshot %s to %s\n", sanitizeName(node.Path), sanitizeName(sn.Name), sanitizeName(final))
	return code
}

// openRetention is how long temporary copies made by `open` are kept.
const openRetention = 24 * time.Hour

// openCmd extracts to a temporary place and hands the result to the desktop
// default handler (plan 7.1). Copies older than a day are removed on each use.
func (a *App) openCmd(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("open", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	sel := fs.String("s", "", "snapshot selector")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 || a.json {
		_, _ = fmt.Fprintln(a.Err, "usage: strata open [-s SEL] PATH")
		return ExitConfig
	}
	p := fs.Arg(0)
	sn, err := core.SelectSnapshot(ctx, b, *sel, a.selectorEnv())
	if err != nil {
		return a.failCode(err)
	}
	node, err := b.Resolve(ctx, sn.Name, p)
	if err != nil {
		return a.lookupFailure(ctx, b, sn, p, err)
	}
	if node.Path == "" {
		a.fail(errors.New("name a file or folder inside the snapshot"))
		return ExitConfig
	}
	base := filepath.Join(a.TempDir(), fmt.Sprintf("strata-open-%d", os.Getuid()))
	if err := ensurePrivateDir(base); err != nil {
		a.fail(err)
		return ExitRepo
	}
	a.pruneOpenCopies(base)
	dir, err := os.MkdirTemp(base, "copy-*")
	if err != nil {
		a.fail(err)
		return ExitRepo
	}
	final := filepath.Join(dir, node.Name)
	if _, err := a.restoreInto(ctx, b, sn, node, final); err != nil {
		_ = os.RemoveAll(dir)
		return a.failCode(err)
	}
	if err := a.Opener(ctx, final); err != nil {
		_, _ = fmt.Fprintf(a.Err, "strata: could not open it with the desktop handler: %v\nThe copy is at %s\n", sanitizeText(err.Error()), sanitizeName(final))
		return ExitRepo
	}
	_, _ = fmt.Fprintf(a.Out, "Opened /%s from snapshot %s (temporary copy: %s)\n", sanitizeName(node.Path), sanitizeName(sn.Name), sanitizeName(final))
	return ExitOK
}

// ensurePrivateDir creates dir (mode 0700) or accepts an existing one only if
// it is a real directory, not a symlink, owned by this user and closed to
// everyone else: the folder lives in a shared temporary area, so anyone may
// have created that name first.
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || !ownedByMe(info) || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("%s is not a private folder of yours (a symlink, someone else's, or open to others); remove it or set TMPDIR to a private place", sanitizeName(dir))
	}
	return nil
}

func (a *App) pruneOpenCopies(base string) {
	entries, err := os.ReadDir(base)
	if err != nil {
		return
	}
	cutoff := a.Now().Add(-openRetention)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "copy-") {
			continue // only what strata made
		}
		if info, err := e.Info(); err == nil && info.ModTime().Before(cutoff) {
			removeTree(filepath.Join(base, e.Name()))
		}
	}
}

// xdgOpen hands path to the desktop's default handler without waiting for it.
func xdgOpen(ctx context.Context, path string) error {
	bin, err := exec.LookPath("xdg-open")
	if err != nil {
		return errors.New("xdg-open is not installed")
	}
	cmd := exec.CommandContext(context.WithoutCancel(ctx), bin, path) // #nosec G204 -- argv only, fixed binary
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// removeTree deletes a restored copy even when the snapshot held read-only
// folders, which RemoveAll alone cannot empty.
func removeTree(root string) {
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700) // #nosec G302 G122 -- owner-only directories inside our private copy folder
		}
		return nil
	})
	_ = os.RemoveAll(root)
}
