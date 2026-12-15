// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/cforqol/strata/internal/core"
	"github.com/cforqol/strata/internal/index"
)

// indexed is implemented by backends that carry the index; without it the
// index commands explain how to enable it.
type indexed interface {
	IndexFS() *index.FS
	IndexSource() index.Source
}

var errNoIndex = errors.New("the index is disabled or unavailable (STRATA_NO_INDEX is set, or its file could not be opened)")

// prepareIndex returns the index, bound to the repository, and the current
// snapshot list (which also reconciles the index with the repository).
func (a *App) prepareIndex(ctx context.Context, b Backend) (indexed, []core.Snapshot, error) {
	ib, ok := b.(indexed)
	if !ok || ib.IndexFS() == nil {
		return nil, nil, errNoIndex
	}
	snaps, err := ib.IndexFS().Snapshots(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := ib.IndexFS().Ready(ctx); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errNoIndex, err)
	}
	return ib, snaps, nil
}

// indexMissing builds what the index lacks, telling the user why it is slow
// (plan 5.5: the first search says so). It is the foreground form of lazy
// indexing: the answer is computed from the repository and kept.
func (a *App) indexMissing(ctx context.Context, ib indexed, snaps []core.Snapshot) error {
	st := ib.IndexFS().Store()
	d, err := st.Drift(ctx, snaps)
	if err != nil || len(d.Unindexed) == 0 {
		return err
	}
	if !a.json {
		if len(d.Unindexed) == d.TotalInRepo {
			_, _ = fmt.Fprintf(a.Err, "strata: first search on this repository: reading %d snapshot(s) to build the index. This is slow once; later searches are instant.\n", len(d.Unindexed))
		} else {
			_, _ = fmt.Fprintf(a.Err, "strata: indexing %d new snapshot(s) first...\n", len(d.Unindexed))
		}
	}
	err = st.IndexMissing(ctx, ib.IndexSource(), snaps, func(sn core.Snapshot, i, n int) {
		if !a.json {
			_, _ = fmt.Fprintf(a.Err, "  [%d/%d] %s\n", i, n, sanitizeName(sn.Name))
		}
	})
	if errors.Is(err, index.ErrBusy) {
		// A background indexer is already at work on the same data: use what is
		// indexed and say so (the results report the gap).
		if !a.json {
			_, _ = fmt.Fprintln(a.Err, "strata: another indexer is busy; answering from what is indexed so far")
		}
		return nil
	}
	return err
}

// indexCmd is `strata index`: status, explicit build, rebuild or the
// detached background run that fall-throughs schedule.
func (a *App) indexCmd(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("index", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	status := fs.Bool("status", false, "report drift between repository and index; change nothing")
	rebuild := fs.Bool("rebuild", false, "discard the index and build it again")
	bg := fs.Bool("background", false, "quiet run used by the automatic indexing")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		_, _ = fmt.Fprintln(a.Err, "usage: strata index [--status | --rebuild]")
		return ExitConfig
	}
	if *bg {
		// Take the lock before touching the index at all: a second detached
		// indexer must not even reconcile it.
		if ib, ok := b.(indexed); ok && ib.IndexFS() != nil {
			unlock, got := ib.IndexFS().Store().TryLock()
			if !got {
				return ExitOK // another indexer is already at work
			}
			defer unlock()
		}
	}
	ib, snaps, err := a.prepareIndex(ctx, b)
	if err != nil {
		return a.failCode(err)
	}
	st := ib.IndexFS().Store()
	if *bg {
		if err := st.IndexMissing(ctx, ib.IndexSource(), snaps, nil); err != nil {
			return a.failCode(err)
		}
		return ExitOK
	}
	if *status {
		return a.indexStatus(ctx, st, snaps)
	}
	if *rebuild {
		if err := st.Rebuild(ctx); err != nil {
			return a.failCode(err)
		}
	}
	if err := a.indexMissing(ctx, ib, snaps); err != nil {
		return a.failCode(err)
	}
	return a.indexStatus(ctx, st, snaps)
}

func (a *App) indexStatus(ctx context.Context, st *index.Store, snaps []core.Snapshot) int {
	d, err := st.Drift(ctx, snaps)
	if err != nil {
		return a.failCode(err)
	}
	if a.json {
		un := make([]string, len(d.Unindexed))
		for i, s := range d.Unindexed {
			un[i] = s.Name
		}
		return a.emitJSON("index", map[string]any{"snapshots": d.TotalInRepo, "indexed": d.TotalInRepo - len(d.Unindexed),
			"unindexed": un, "vanished": nonNil(d.Vanished), "rewritten": nonNil(d.Rewritten), "clean": d.Clean()})
	}
	_, _ = fmt.Fprintf(a.Out, "index: %d of %d snapshot(s) indexed\n", d.TotalInRepo-len(d.Unindexed), d.TotalInRepo)
	for _, s := range d.Unindexed {
		_, _ = fmt.Fprintf(a.Out, "  not indexed: %s\n", sanitizeName(s.Name))
	}
	for _, n := range d.Vanished {
		_, _ = fmt.Fprintf(a.Out, "  no longer in the repository (will be removed): %s\n", sanitizeName(n))
	}
	for _, n := range d.Rewritten {
		_, _ = fmt.Fprintf(a.Out, "  rewritten in the repository (will be reindexed): %s\n", sanitizeName(n))
	}
	if d.Clean() {
		_, _ = fmt.Fprintln(a.Out, "index and repository agree")
	}
	return ExitOK
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// parseSize reads 512, 10K, 1.5M, 2G, 1T (binary multiples, optional "iB"/"B").
func parseSize(s string) (int64, error) {
	t := strings.ToUpper(strings.TrimSpace(s))
	t = strings.TrimSuffix(strings.TrimSuffix(t, "B"), "I")
	mult := int64(1)
	if t != "" {
		switch t[len(t)-1] {
		case 'K':
			mult = 1 << 10
		case 'M':
			mult = 1 << 20
		case 'G':
			mult = 1 << 30
		case 'T':
			mult = 1 << 40
		}
		if mult != 1 {
			t = t[:len(t)-1]
		}
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil || f < 0 || f*float64(mult) > 1<<62 {
		return 0, fmt.Errorf("invalid size %q (examples: 512, 10K, 1.5M, 2G)", s)
	}
	return int64(f * float64(mult)), nil
}

// parseWhen reads a date or time in the user's zone. A bare date as an upper
// bound includes that whole day.
func (a *App) parseWhen(s string, upper bool) (time.Time, error) {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, s, a.loc()); err == nil {
			return t, nil
		}
	}
	t, err := time.ParseInLocation("2006-01-02", s, a.loc())
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid date %q (use YYYY-MM-DD or YYYY-MM-DDTHH:MM)", s)
	}
	if upper {
		t = t.AddDate(0, 0, 1).Add(-time.Nanosecond)
	}
	return t, nil
}

type jsonHit struct {
	Path        string         `json:"path"`
	Kind        string         `json:"kind"`
	Size        int64          `json:"size"`
	MTime       string         `json:"mtime,omitempty"`
	Versions    int            `json:"versions"`
	Snapshots   int            `json:"snapshots"`
	Newest      jsonSnapshot   `json:"newest"`
	Oldest      jsonSnapshot   `json:"oldest"`
	Deleted     bool           `json:"deleted"`
	Occurrences []jsonOccurred `json:"occurrences,omitempty"`
}

type jsonOccurred struct {
	Snapshot jsonSnapshot `json:"snapshot"`
	Size     int64        `json:"size"`
	MTime    string       `json:"mtime,omitempty"`
}

func rfc(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

// findCmd is `strata find`: name search across all snapshots (plan 7.3).
func (a *App) findCmd(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("find", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	pathMode := fs.Bool("p", false, "match the full path instead of the name")
	job := fs.String("job", "", "only snapshots of this job (name prefix)")
	after := fs.String("after", "", "modified on or after DATE")
	before := fs.String("before", "", "modified on or before DATE")
	minS := fs.String("min-size", "", "at least this size (10K, 1.5M, 2G)")
	maxS := fs.String("max-size", "", "at most this size")
	latest := fs.Bool("latest", false, "only what is in the newest snapshot")
	deleted := fs.Bool("deleted", false, "only what is gone from the newest snapshot")
	all := fs.Bool("all-versions", false, "list every snapshot a result occurs in")
	limit := fs.Int("n", 100, "maximum results")
	noIndex := fs.Bool("no-index", false, "search only what is indexed already; do not wait for indexing")
	usage := func() int {
		_, _ = fmt.Fprintln(a.Err, "usage: strata find [-p] [--job J] [--after D] [--before D] [--min-size S] [--max-size S] [--latest|--deleted] [--all-versions] [-n N] [--no-index] QUERY")
		return ExitConfig
	}
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 || (*latest && *deleted) {
		return usage()
	}
	q := index.Query{Text: fs.Arg(0), PathMode: *pathMode, Job: *job, LatestOnly: *latest, DeletedOnly: *deleted, Expand: *all, Limit: *limit}
	var err error
	if *after != "" {
		if q.After, err = a.parseWhen(*after, false); err != nil {
			a.fail(err)
			return ExitConfig
		}
	}
	if *before != "" {
		if q.Before, err = a.parseWhen(*before, true); err != nil {
			a.fail(err)
			return ExitConfig
		}
	}
	if *minS != "" {
		if q.MinSize, err = parseSize(*minS); err != nil {
			a.fail(err)
			return ExitConfig
		}
	}
	if *maxS != "" {
		m, err := parseSize(*maxS)
		if err != nil {
			a.fail(err)
			return ExitConfig
		}
		q.MaxSize = &m
	}
	ib, snaps, err := a.prepareIndex(ctx, b)
	if err != nil {
		return a.failCode(err)
	}
	if !*noIndex {
		if err := a.indexMissing(ctx, ib, snaps); err != nil {
			return a.failCode(err)
		}
	}
	res, err := ib.IndexFS().Store().Search(ctx, q, snaps)
	if err != nil {
		a.fail(err)
		return ExitConfig
	}
	return a.printFind(q, res)
}

func (a *App) printFind(q index.Query, res index.SearchResult) int {
	if a.json {
		hits := make([]jsonHit, len(res.Hits))
		for i, h := range res.Hits {
			jh := jsonHit{Path: h.Path, Kind: string(h.Kind), Size: h.Size, MTime: rfc(h.MTime), Versions: h.Versions, Snapshots: h.Snapshots,
				Newest: jsonSnap(h.Newest), Oldest: jsonSnap(h.Oldest), Deleted: h.Deleted}
			for _, o := range h.Occurrences {
				jh.Occurrences = append(jh.Occurrences, jsonOccurred{Snapshot: jsonSnap(o.Snapshot), Size: o.Node.Size, MTime: rfc(o.Node.MTime)})
			}
			hits[i] = jh
		}
		return a.emitJSON("find", map[string]any{"query": q.Text, "hits": hits, "truncated": res.Truncated,
			"coverage": map[string]any{"indexed": res.Indexed, "total": res.Total, "unindexed": nonNil(res.Unindexed)}})
	}
	st := a.style()
	tw := tabwriter.NewWriter(a.Out, 0, 4, 2, ' ', 0)
	for _, h := range res.Hits {
		name := "/" + h.Path
		if h.Kind == core.KindDir {
			name += "/"
		}
		note := fmt.Sprintf("%d version(s) in %d snapshot(s)", h.Versions, h.Snapshots)
		if h.Deleted {
			note += ", deleted (last seen in " + sanitizeName(h.Newest.Name) + ")"
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", st.paint("1", sanitizeName(name)), humanSize(h.Size), a.stamp(h.Newest.Time), note)
		for _, o := range h.Occurrences {
			_, _ = fmt.Fprintf(tw, "    %s\t%s\t%s\t\n", sanitizeName(o.Snapshot.Name), humanSize(o.Node.Size), a.stamp(o.Node.MTime))
		}
	}
	_ = tw.Flush()
	if len(res.Hits) == 0 {
		_, _ = fmt.Fprintf(a.Out, "no match for %q in %d indexed snapshot(s)\n", q.Text, res.Indexed)
	}
	if res.Truncated {
		_, _ = fmt.Fprintln(a.Err, "strata: more results exist; narrow the query or raise -n")
	}
	if n := len(res.Unindexed); n > 0 {
		_, _ = fmt.Fprintf(a.Err, "strata: %d of %d snapshot(s) are not indexed yet, so this answer may be incomplete (run `strata index`).\n", n, res.Total)
	}
	return ExitOK
}

// historyCmd is `strata history PATH`: every version, including where it vanished.
func (a *App) historyCmd(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("history", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	noIndex := fs.Bool("no-index", false, "use only what is indexed already")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		_, _ = fmt.Fprintln(a.Err, "usage: strata history [--no-index] PATH")
		return ExitConfig
	}
	p, err := core.NormalizePath(fs.Arg(0))
	if err != nil {
		return a.failCode(err)
	}
	ib, snaps, err := a.prepareIndex(ctx, b)
	if err != nil {
		return a.failCode(err)
	}
	if !*noIndex {
		if err := a.indexMissing(ctx, ib, snaps); err != nil {
			return a.failCode(err)
		}
	}
	h, err := ib.IndexFS().Store().History(ctx, p, snaps)
	if err != nil {
		return a.failCode(err)
	}
	if a.json {
		type entry struct {
			Snapshot jsonSnapshot `json:"snapshot"`
			Change   string       `json:"change,omitempty"`
			Present  bool         `json:"present"`
			Size     int64        `json:"size"`
			MTime    string       `json:"mtime,omitempty"`
		}
		es := make([]entry, len(h.Entries))
		for i, e := range h.Entries {
			es[i] = entry{Snapshot: jsonSnap(e.Snapshot), Change: string(e.Change), Present: e.Change != core.Removed, Size: e.Node.Size, MTime: rfc(e.Node.MTime)}
		}
		return a.emitJSON("history", map[string]any{"path": p, "entries": es, "unindexed": nonNil(h.Unindexed)})
	}
	if len(h.Entries) == 0 {
		_, _ = fmt.Fprintf(a.Out, "/%s is in none of the %d indexed snapshot(s)\n", sanitizeName(p), len(snaps)-len(h.Unindexed))
	}
	tw := tabwriter.NewWriter(a.Out, 0, 4, 2, ' ', 0)
	for _, e := range h.Entries {
		what := string(e.Change)
		switch {
		case e.Unchanged:
			what = "unchanged"
		case e.Change == core.Removed:
			what = "gone"
		}
		size, mt := humanSize(e.Node.Size), a.stamp(e.Node.MTime)
		if e.Change == core.Removed {
			size, mt = "", ""
		}
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", sanitizeName(e.Snapshot.Name), a.stamp(e.Snapshot.Time), what, size, mt)
	}
	_ = tw.Flush()
	if n := len(h.Unindexed); n > 0 {
		_, _ = fmt.Fprintf(a.Err, "strata: %d snapshot(s) are not indexed and are missing from this history (run `strata index`).\n", n)
	}
	return ExitOK
}

type drillFailure struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// drillCmd is `strata drill`: restore a size-stratified sample into a
// temporary place, verify it and report (plan 16). It never touches the
// repository or the user's data.
func (a *App) drillCmd(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("drill", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	sel := fs.String("s", "", "snapshot selector (default: @latest)")
	per := fs.Int("n", 3, "files per size class")
	seed := fs.Int64("seed", 0, "sample seed (default: today, so a day's drill is repeatable)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || *per < 1 || *per > 1000 {
		_, _ = fmt.Fprintln(a.Err, "usage: strata drill [-s SEL] [-n FILES_PER_SIZE_CLASS] [--seed N]")
		return ExitConfig
	}
	rep, err := a.runDrill(ctx, b, *sel, *per, *seed)
	if err != nil {
		return a.failCode(err)
	}
	sn, failures, bytesChecked, checked := rep.Snap, rep.Failures, rep.Bytes, rep.Checked
	ok := len(failures) == 0
	if a.json {
		code := a.emitJSON("drill", map[string]any{"snapshot": jsonSnap(sn), "checked": checked, "bytes": bytesChecked,
			"failures": nonNilF(failures), "ok": ok})
		if code == ExitOK && !ok {
			return ExitRepo
		}
		return code
	}
	_, _ = fmt.Fprintf(a.Out, "restore drill of %s: %d file(s), %s verified\n", sanitizeName(sn.Name), checked, humanSize(bytesChecked))
	if checked == 0 {
		_, _ = fmt.Fprintln(a.Out, "nothing to sample: the snapshot holds no regular files")
	}
	for _, f := range failures {
		_, _ = fmt.Fprintf(a.Out, "  FAILED /%s: %s\n", sanitizeName(f.Path), f.Reason)
	}
	if ok {
		_, _ = fmt.Fprintln(a.Out, "ok: the sample restored and matched")
		return ExitOK
	}
	_, _ = fmt.Fprintf(a.Out, "FAILED: %d of %d file(s) did not restore correctly\n", len(failures), checked)
	return ExitRepo
}

// drillReport is the outcome of a restore drill.
type drillReport struct {
	Snap     core.Snapshot
	Checked  int
	Bytes    int64
	Failures []drillFailure
}

// runDrill restores a size-stratified sample of snapshot sel into a private
// temporary directory and verifies it (plan 16). A returned error means the
// drill itself could not run; verification failures are in the report.
func (a *App) runDrill(ctx context.Context, b Backend, sel string, per int, seed int64) (drillReport, error) {
	var rep drillReport
	ib, _, err := a.prepareIndex(ctx, b)
	if err != nil {
		return rep, err
	}
	sn, err := core.SelectSnapshot(ctx, b, sel, a.selectorEnv())
	if err != nil {
		return rep, err
	}
	st := ib.IndexFS().Store()
	if !st.Complete(ctx, sn.Name) {
		if !a.json {
			_, _ = fmt.Fprintf(a.Err, "strata: reading snapshot %s to choose a sample (slow once)...\n", sanitizeName(sn.Name))
		}
		if _, err := st.IndexSnapshot(ctx, ib.IndexSource(), sn); err != nil {
			return rep, err
		}
	}
	if seed == 0 {
		seed = a.Now().UTC().Unix() / 86400
	}
	items, err := st.Sample(ctx, sn.Name, per, seed)
	if err != nil {
		return rep, err
	}
	tmpBase := os.TempDir()
	if a.TempDir != nil {
		tmpBase = a.TempDir()
	}
	tmp, err := os.MkdirTemp(tmpBase, "strata-drill-")
	if err != nil {
		return rep, err
	}
	defer func() { _ = os.RemoveAll(tmp) }()

	var failures []drillFailure
	var bytesChecked int64
	checked := 0
	for i, it := range items {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		dest := filepath.Join(tmp, strconv.Itoa(i))
		if err := os.Mkdir(dest, 0o700); err != nil {
			return rep, err
		}
		if reason := a.drillOne(ctx, b, sn, it.Node, dest); reason != "" {
			failures = append(failures, drillFailure{Path: it.Node.Path, Reason: reason})
		} else {
			bytesChecked += it.Node.Size
		}
		checked++
	}
	rep.Snap, rep.Checked, rep.Bytes, rep.Failures = sn, checked, bytesChecked, failures
	return rep, nil
}

func nonNilF(f []drillFailure) []drillFailure {
	if f == nil {
		return []drillFailure{}
	}
	return f
}

// drillOne restores one file and checks it; a non-empty result is the reason
// it failed. The restored bytes must have the recorded size and equal the
// bytes streamed from the same snapshot, so both read paths are exercised.
func (a *App) drillOne(ctx context.Context, b Backend, sn core.Snapshot, n core.Node, dest string) string {
	if _, err := b.Restore(ctx, sn.Name, n.Path, dest); err != nil {
		return "restore failed: " + err.Error()
	}
	got := filepath.Join(dest, n.Name)
	fi, err := os.Lstat(got)
	if err != nil {
		return "restored file is missing"
	}
	if fi.Size() != n.Size {
		return fmt.Sprintf("size %d, recorded %d", fi.Size(), n.Size)
	}
	sum1, err := hashFile(got)
	if err != nil {
		return "cannot read restored file: " + err.Error()
	}
	rc, err := b.Open(ctx, sn.Name, n.Path)
	if err != nil {
		return "cannot stream: " + err.Error()
	}
	defer func() { _ = rc.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, rc); err != nil {
		return "stream failed: " + err.Error()
	}
	if hex.EncodeToString(h.Sum(nil)) != sum1 {
		return "restored content differs from the stored stream"
	}
	return ""
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p) // #nosec G304 -- a file this process just restored into its own temporary directory
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
