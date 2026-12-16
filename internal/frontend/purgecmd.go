// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/config"
	"github.com/cforqol/strata/internal/core"
	"github.com/cforqol/strata/internal/policy"
)

const forgetUsage = `usage: strata forget [--confirm NAME] [--no-safety-snapshot] SNAPSHOT

Deletes exactly one snapshot (a name or selector such as @2024-11-20). Every other snapshot is untouched.
It can only be undone by restoring the storage snapshot taken first, so you are asked to restate the name.
Unavailable when the repository is append-only.
`

const purgeUsage = `usage: strata purge [--dry-run] [--confirm PATH] [--no-safety-snapshot] PATH

Removes PATH from EVERY snapshot (a credential that should never have been captured). It rewrites history and
can only be undone by restoring the storage snapshot taken first. You are asked to restate the path to confirm.
PATH is relative to the snapshot root, as strata ls shows it. Needs the configuration file (append-only setting
and storage dataset); refused while the repository is mounted or append-only.
  --dry-run             list the affected snapshots and change nothing
  --no-safety-snapshot  run without a storage snapshot to fall back on (strongly discouraged)
Purged data stays in the server's storage snapshots (the safety snapshot and every strata-auto snapshot) until
they expire; destroy them on the server to remove it sooner.
`

// purger is implemented by backends that can rewrite the repository.
type purger interface{ PurgeRepo() policy.PurgeRepo }

// defaultCapture runs argv (no shell) and returns its standard output.
func defaultCapture(ctx context.Context, argv []string) ([]byte, error) {
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("empty command")
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- argv built from validated configuration, never a shell string
	cmd.Stdout = &limitedBuffer{buf: &stdout, max: 1 << 20}
	cmd.Stderr = &limitedBuffer{buf: &stderr, max: 4096}
	if err := cmd.Run(); err != nil {
		if s := policy.Excerpt(stderr.String()); s != "" {
			return nil, fmt.Errorf("%w: %s", err, s)
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// storageFor builds the storage layer for the destination; nil when no
// dataset is configured.
func (a *App) storageFor(d config.Destination) policy.Storage {
	if d.Dataset == "" {
		return nil
	}
	if a.Storage != nil {
		return a.Storage(d)
	}
	var admin []string
	target := d.StorageAdmin
	if target == "" {
		target = d.Host
	}
	if target != "" {
		admin = []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "--", target}
	}
	run := a.Capture
	if run == nil {
		run = defaultCapture
	}
	return policy.ZFS{Dataset: d.Dataset, Admin: admin, Run: run}
}

// mountedReason reports why the repository counts as mounted ("" when not):
// a borg FUSE mount of it, seen in the kernel's mount table.
func (a *App) mountedReason(d config.Destination, b Backend) string {
	if a.Mounted != nil {
		return a.Mounted(d)
	}
	if info, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		if why := borgMount(string(info)); why != "" {
			return why
		}
	}
	if lb, ok := b.(lockInspector); ok {
		if owners, err := lb.LiveLocks(); err == nil && len(owners) > 0 {
			return fmt.Sprintf("the repository is in use by process %d", owners[0].PID)
		}
	}
	return ""
}

// lockInspector is implemented by backends over a local repository.
type lockInspector interface {
	LiveLocks() ([]adapter.LockOwner, error)
}

// borgMount scans mountinfo text for a borg FUSE mount. Borg names every mount
// "borgfs" (source borgfs, fstype fuse or fuse.borgfs), so the repository behind it
// cannot be told from the table: any borg mount counts, which errs on the safe
// side. The repository's own lock (see mountedReason) covers local repositories
// precisely.
func borgMount(mountinfo string) string {
	for _, line := range strings.Split(mountinfo, "\n") {
		_, tail, ok := strings.Cut(line, " - ")
		if !ok {
			continue
		}
		// fstype and source: "fuse.borgfs borgfs" or, as util-linux and the kernel
		// show it on some systems, plain "fuse borgfs".
		if f := strings.Fields(tail); len(f) > 0 && (strings.Contains(f[0], "borgfs") || (len(f) > 1 && f[1] == "borgfs")) {
			if fields := strings.Fields(line); len(fields) > 4 {
				return "a borg mount is active at " + fields[4] + "; unmount it first"
			}
			return "a borg mount is active; unmount it first"
		}
	}
	return ""
}

// confirmation returns what the user restated: the flag value, or a line
// read from standard input (so a pipe can confirm in a script).
func (a *App) confirmation(flagVal, prompt string) string {
	if flagVal != "" {
		return flagVal
	}
	if a.In == nil {
		return ""
	}
	_, _ = fmt.Fprint(a.Err, prompt)
	line, _ := bufio.NewReader(io.LimitReader(a.In, 4096)).ReadString('\n')
	return strings.TrimRight(line, "\r\n")
}

func (a *App) rewriteDeps(ctx context.Context, b Backend, cfg *config.Config) (policy.PurgeDeps, error) {
	pb, ok := b.(purger)
	if !ok {
		return policy.PurgeDeps{}, errors.New("this backend cannot rewrite the repository")
	}
	d := cfg.Destination
	deps := policy.PurgeDeps{
		Repo: pb.PurgeRepo(), Store: a.storageFor(d), AppendOnly: d.AppendOnly, Now: a.Now,
		Mounted: func() string { return a.mountedReason(d, b) },
		Archives: func(ctx context.Context, path string) ([]string, error) {
			vl, err := b.Versions(ctx, path, 0)
			if err != nil {
				return nil, err
			}
			names := make([]string, 0, len(vl.Versions))
			for _, v := range vl.Versions {
				names = append(names, v.Snapshot.Name)
			}
			return names, nil
		},
		Reindex: func(ctx context.Context) error {
			ib, ok := b.(indexed)
			if !ok || ib.IndexFS() == nil {
				return nil
			}
			st := ib.IndexFS().Store()
			_, err := ib.IndexFS().Snapshots(ctx)
			if err == nil {
				err = st.Scrub(ctx)
			}
			if err != nil {
				// Purged names must not stay searchable: the index is disposable, so delete it.
				if derr := st.Discard(); derr != nil {
					return fmt.Errorf("%w; and the index could not be deleted: %w", err, derr)
				}
				return fmt.Errorf("%w; the index was deleted", err)
			}
			return nil
		},
		Progress: func(s policy.PurgeStep) {
			if !a.json {
				_, _ = fmt.Fprintf(a.Err, "strata: step %d: %s: %s %s\n", s.N, s.Name, s.Status, sanitizeName(s.Detail))
			}
		},
	}
	if lp := a.cur.LockPath; lp != "" {
		deps.Lock = func() (func(), bool, error) { return policy.FileLock(lp) }
	}
	if d.Dataset == "" && d.Host == "" {
		deps.LocalSpace = func() (int64, int64, error) { return localSpace(d.RepoPath) }
	}
	return deps, nil
}

// localSpace measures free space and the repository's size on disk.
func localSpace(repo string) (free, need int64, err error) {
	u, err := policy.LocalUsage(repo)
	if err != nil {
		return 0, 0, err
	}
	err = filepath.WalkDir(repo, func(_ string, e os.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if e.Type().IsRegular() {
			if info, ierr := e.Info(); ierr == nil {
				need += info.Size()
			}
		}
		return nil
	})
	return u.Total - u.Used, need, err
}

// rewriteCode maps a purge or forget error to an exit code.
func (a *App) rewriteCode(err error) int {
	switch {
	case errors.Is(err, policy.ErrAppendOnly), errors.Is(err, policy.ErrConfirm), errors.Is(err, policy.ErrNoSafetyNet),
		errors.Is(err, policy.ErrMounted), errors.Is(err, policy.ErrBusy):
		a.fail(err)
		return ExitConfig
	case errors.Is(err, policy.ErrNothingToPurge):
		a.fail(err)
		return ExitNotFound
	}
	return a.failCode(err)
}

func (a *App) rewriteConfig() (*config.Config, int) {
	if a.cur.Config == nil {
		a.fail(errors.New("this command needs the configuration file (it records the append-only setting and the storage dataset); --repo alone is not enough"))
		return nil, ExitConfig
	}
	return a.cur.Config, ExitOK
}

func (a *App) emitRewrite(command string, res policy.PurgeResult, extra map[string]any, err error) int {
	if !a.json {
		return ExitOK
	}
	fields := map[string]any{"steps": res.Steps, "affected": res.Affected, "safety_snapshot": res.Safety,
		"rolled_back": res.RolledBack, "expired": res.Expired, "ok": err == nil}
	for k, v := range extra {
		fields[k] = v
	}
	if err != nil {
		fields["error"] = policy.Excerpt(err.Error())
	}
	return a.emitJSON(command, fields)
}

func (a *App) forgetCmd(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("forget", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	fs.Usage = func() {}
	confirm := fs.String("confirm", "", "")
	noSafety := fs.Bool("no-safety-snapshot", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		_, _ = fmt.Fprint(a.Err, forgetUsage)
		return ExitConfig
	}
	cfg, code := a.rewriteConfig()
	if cfg == nil {
		return code
	}
	sn, err := core.SelectSnapshot(ctx, b, fs.Arg(0), a.selectorEnv())
	if err != nil {
		return a.failCode(err)
	}
	deps, err := a.rewriteDeps(ctx, b, cfg)
	if err != nil {
		a.fail(err)
		return ExitConfig
	}
	conf := a.confirmation(*confirm, fmt.Sprintf("This deletes snapshot %s. Type its name to confirm: ", sanitizeName(sn.Name)))
	res, err := policy.Forget(ctx, deps, policy.ForgetRequest{Snapshot: sn.Name, Confirm: conf, AllowNoSafety: *noSafety, Grace: cfg.Destination.SafetyRetention})
	if err != nil {
		if c := a.emitRewrite("forget", res, map[string]any{"snapshot": sn.Name}, err); c != ExitOK {
			return c
		}
		return a.rewriteCode(err)
	}
	if a.json {
		return a.emitRewrite("forget", res, map[string]any{"snapshot": sn.Name}, nil)
	}
	_, _ = fmt.Fprintf(a.Out, "Deleted snapshot %s.", sanitizeName(sn.Name))
	if res.Safety != "" {
		_, _ = fmt.Fprintf(a.Out, " To undo it within %s, restore the storage snapshot %s.", cfg.Destination.SafetyRetention.Round(time.Hour), res.Safety)
	}
	_, _ = fmt.Fprintln(a.Out)
	return ExitOK
}

func (a *App) purgeCmd(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("purge", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	fs.Usage = func() {}
	confirm := fs.String("confirm", "", "")
	dry := fs.Bool("dry-run", false, "")
	noSafety := fs.Bool("no-safety-snapshot", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		_, _ = fmt.Fprint(a.Err, purgeUsage)
		return ExitConfig
	}
	cfg, code := a.rewriteConfig()
	if cfg == nil {
		return code
	}
	path, err := policy.CleanPurgePath(fs.Arg(0))
	if err != nil {
		a.fail(err)
		return ExitConfig
	}
	deps, err := a.rewriteDeps(ctx, b, cfg)
	if err != nil {
		a.fail(err)
		return ExitConfig
	}
	conf := path // a dry run changes nothing and needs no confirmation
	if !*dry {
		conf = a.confirmation(*confirm, fmt.Sprintf("This removes %s from EVERY snapshot. Type the path to confirm: ", sanitizeName(path)))
	}
	res, err := policy.Purge(ctx, deps, policy.PurgeRequest{Path: path, Confirm: conf, DryRun: *dry, AllowNoSafety: *noSafety, Grace: cfg.Destination.SafetyRetention})
	extra := map[string]any{"path": path, "dry_run": *dry}
	if err != nil {
		if c := a.emitRewrite("purge", res, extra, err); c != ExitOK {
			return c
		}
		return a.rewriteCode(err)
	}
	if a.json {
		return a.emitRewrite("purge", res, extra, nil)
	}
	switch {
	case *dry:
		_, _ = fmt.Fprintf(a.Out, "Would rewrite %d snapshot(s): %s\n", len(res.Affected), sanitizeName(strings.Join(res.Affected, ", ")))
	default:
		_, _ = fmt.Fprintf(a.Out, "Purged %s from %d snapshot(s).", sanitizeName(path), len(res.Affected))
		if res.Safety != "" {
			_, _ = fmt.Fprintf(a.Out, " Safety snapshot %s is kept for %s.", res.Safety, cfg.Destination.SafetyRetention.Round(time.Hour))
		}
		_, _ = fmt.Fprintln(a.Out)
		if d := cfg.Destination; d.Dataset != "" || d.Host != "" {
			_, _ = fmt.Fprintln(a.Out, purgeStorageNote)
		}
	}
	return ExitOK
}

// purgeStorageNote is shown after a purge: storage snapshots still hold the old data.
const purgeStorageNote = "Note: the purged data is still inside the server's storage snapshots (the safety snapshot and every strata-auto snapshot) until they expire. Destroy those snapshots on the server to remove it sooner."
