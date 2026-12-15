// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/core"
)

func (a *App) list(ctx context.Context, b Backend, args []string) int {
	if len(args) != 0 {
		a.fail(errors.New("list takes no arguments"))
		return ExitConfig
	}
	snaps, err := b.Snapshots(ctx)
	if err != nil {
		return a.failCode(err)
	}
	if a.json {
		out := make([]jsonSnapshot, len(snaps))
		for i, s := range snaps {
			out[i] = jsonSnap(s)
		}
		return a.emitJSON("list", map[string]any{"snapshots": out})
	}
	if len(snaps) == 0 {
		_, _ = fmt.Fprintln(a.Out, "No snapshots yet. Create one with: strata run PATH...")
		return ExitOK
	}
	st := a.style()
	now := a.Now()
	tw := tabwriter.NewWriter(a.Out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, st.paint("1", "SNAPSHOT")+"\t"+st.paint("1", "TIME")+"\t"+st.paint("1", "AGE"))
	for _, s := range snaps {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", sanitizeName(s.Name), a.stamp(s.Time), age(now.Sub(s.Time)))
	}
	_ = tw.Flush()
	a.healthStrip(st)
	return ExitOK
}

func age(d time.Duration) string {
	switch {
	case d < 0:
		return "in the future"
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

func (a *App) cat(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("cat", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	snap := fs.String("s", "", "snapshot selector")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 || a.json {
		_, _ = fmt.Fprintln(a.Err, "usage: strata cat [-s SEL] PATH   (streams raw bytes; --json does not apply)")
		return ExitConfig
	}
	sn, err := core.SelectSnapshot(ctx, b, *snap, a.selectorEnv())
	if err != nil {
		return a.failCode(err)
	}
	rc, err := b.Open(ctx, sn.Name, fs.Arg(0))
	if err != nil {
		return a.lookupFailure(ctx, b, sn, fs.Arg(0), err)
	}
	defer func() { _ = rc.Close() }()
	if _, err := io.Copy(a.Out, rc); err != nil {
		return a.failCode(err)
	}
	return ExitOK
}

func (a *App) backup(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	name := fs.String("name", "", "snapshot name (default: strata-<UTC time>)")
	oneFS := fs.Bool("one-file-system", true, "do not cross filesystem boundaries")
	jobs := fs.String("job", "", "comma-separated job names (without PATH: run the configured jobs)")
	if err := fs.Parse(args); err != nil {
		_, _ = fmt.Fprintln(a.Err, "usage: strata run [--job A,B] | strata run [--name N] PATH...")
		return ExitConfig
	}
	if fs.NArg() == 0 && *name == "" {
		return a.runJobs(ctx, b, *jobs)
	}
	if fs.NArg() == 0 || *jobs != "" {
		_, _ = fmt.Fprintln(a.Err, "usage: strata run [--job A,B] | strata run [--name N] PATH...")
		return ExitConfig
	}
	if *name == "" {
		*name = "strata-" + a.Now().UTC().Format("20060102T150405Z")
	}
	paths := make([]string, 0, fs.NArg())
	for _, p := range fs.Args() {
		abs, err := filepath.Abs(p)
		if err != nil {
			a.fail(err)
			return ExitConfig
		}
		paths = append(paths, abs)
	}
	res, err := b.Create(ctx, *name, paths, adapter.CreateOptions{OneFileSystem: *oneFS})
	if err != nil {
		return a.failCode(err)
	}
	code := ExitOK
	if res.Warnings {
		_, _ = fmt.Fprintln(a.Err, "warning: some files could not be read; the snapshot is otherwise complete")
		code = ExitPartial
	}
	if a.json {
		if c := a.emitJSON("run", map[string]any{
			"snapshot": map[string]string{"name": res.Name, "id": res.ID}, "files": res.Files,
			"original_size": res.OriginalSize, "compressed_size": res.CompressedSize, "stored_size": res.DedupSize,
			"duration_seconds": res.Duration.Seconds(), "warnings": res.Warnings, "exit_code": code,
		}); c != ExitOK {
			return c
		}
		return code
	}
	_, _ = fmt.Fprintf(a.Out, "snapshot %s created: %d files, %d bytes read, %d bytes stored, %s\n",
		sanitizeName(res.Name), res.Files, res.OriginalSize, res.DedupSize, res.Duration.Round(time.Millisecond))
	return code
}
