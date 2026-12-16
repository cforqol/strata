// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/cforqol/strata/internal/core"
)

const mountUsage = `usage: strata mount [-s SEL | --all] MOUNTPOINT
       strata unmount MOUNTPOINT

Exposes a snapshot (default @latest) or, with --all, every snapshot (one folder each) as a read-only
filesystem, for bulk work with ordinary tools. MOUNTPOINT must be an existing empty folder.
Unmount before changing history (purge and forget refuse while anything is mounted) and when done.
`

// mounter is implemented by backends that can mount the repository.
type mounter interface {
	Mount(ctx context.Context, archive, mountpoint string) error
	Unmount(ctx context.Context, mountpoint string) error
}

func (a *App) mountCmd(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("mount", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	fs.Usage = func() {}
	sel := fs.String("s", "", "")
	all := fs.Bool("all", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 || (*all && *sel != "") {
		_, _ = fmt.Fprint(a.Err, mountUsage)
		return ExitConfig
	}
	m, ok := b.(mounter)
	if !ok {
		a.fail(errors.New("this backend cannot mount"))
		return ExitConfig
	}
	mp, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		a.fail(err)
		return ExitConfig
	}
	if err := emptyDir(mp); err != nil {
		a.fail(err)
		return ExitConfig
	}
	archive := ""
	if !*all {
		sn, err := core.SelectSnapshot(ctx, b, *sel, a.selectorEnv())
		if err != nil {
			return a.failCode(err)
		}
		archive = sn.Name
	}
	if err := m.Mount(ctx, archive, mp); err != nil {
		return a.failCode(err)
	}
	if a.json {
		return a.emitJSON("mount", map[string]any{"mountpoint": mp, "snapshot": archive, "all": *all})
	}
	what := "every snapshot"
	if archive != "" {
		what = "snapshot " + sanitizeName(archive)
	}
	_, _ = fmt.Fprintf(a.Out, "Mounted %s read-only at %s. Unmount with: strata unmount %s\n", what, sanitizeName(mp), sanitizeName(mp))
	return ExitOK
}

func (a *App) unmountCmd(ctx context.Context, b Backend, args []string) int {
	if len(args) != 1 {
		_, _ = fmt.Fprint(a.Err, mountUsage)
		return ExitConfig
	}
	m, ok := b.(mounter)
	if !ok {
		a.fail(errors.New("this backend cannot mount"))
		return ExitConfig
	}
	mp, err := filepath.Abs(args[0])
	if err != nil {
		a.fail(err)
		return ExitConfig
	}
	if err := m.Unmount(ctx, mp); err != nil {
		return a.failCode(err)
	}
	if a.json {
		return a.emitJSON("unmount", map[string]any{"mountpoint": mp})
	}
	_, _ = fmt.Fprintf(a.Out, "Unmounted %s.\n", sanitizeName(mp))
	return ExitOK
}

// emptyDir requires an existing, empty directory.
func emptyDir(p string) error {
	st, err := os.Stat(p)
	if err != nil {
		return fmt.Errorf("mount point %s does not exist: create an empty folder first", sanitizeName(p))
	}
	if !st.IsDir() {
		return fmt.Errorf("mount point %s is not a folder", sanitizeName(p))
	}
	es, err := os.ReadDir(p)
	if err != nil {
		return err
	}
	if len(es) > 0 {
		return fmt.Errorf("mount point %s is not empty", sanitizeName(p))
	}
	return nil
}

// warnActiveMount tells the user, before a run, that a mount holds the repository.
func (a *App) warnActiveMount() {
	if why := a.activeMountWarning(); why != "" && !a.json {
		_, _ = fmt.Fprintf(a.Err, "strata: warning: %s; the run may wait for it or fail on the repository lock\n", why)
	}
}

// activeMountWarning is shown before a run when a borg mount exists: it holds
// the repository, and a run may have to wait for it (plan 18.2).
func (a *App) activeMountWarning() string {
	return borgMount(a.mountTable())
}

// mountTable is the mount table text: the injected one, else the kernel's.
func (a *App) mountTable() string {
	if a.MountInfo != nil {
		return a.MountInfo()
	}
	b, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return ""
	}
	return string(b)
}
