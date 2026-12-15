// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/cforqol/strata/internal/core"
)

// Query is a name search (plan 7.3). Search matches names and folders, never
// file contents.
type Query struct {
	Text string
	// PathMode matches the full path instead of the basename.
	PathMode bool
	// Job keeps snapshots whose name starts with the job name followed by "-"
	// or is exactly the job name.
	Job string
	// Modified range on the entry's modification time; zero means unbounded.
	After, Before time.Time
	// Size range in bytes: MinSize 0 and a nil MaxSize mean unbounded.
	MinSize int64
	MaxSize *int64
	// LatestOnly keeps entries present in the newest indexed snapshot.
	LatestOnly bool
	// DeletedOnly keeps entries present in some snapshot but absent from the newest.
	DeletedOnly bool
	// Expand lists every snapshot a hit occurs in.
	Expand bool
	// Limit caps the number of hits after ranking; 0 means 100.
	Limit int
}

// Hit is one matching path with its versions collapsed (a display heuristic:
// versions with the same size and modification time are grouped; the content
// may still differ, so nothing may be decided from it).
type Hit struct {
	Path        string
	Kind        core.Kind
	Size        int64 // of the newest occurrence
	MTime       time.Time
	Versions    int // distinct (size, mtime) pairs
	Snapshots   int // snapshots containing the path
	Newest      core.Snapshot
	Oldest      core.Snapshot
	Deleted     bool           // absent from the newest indexed snapshot
	Occurrences []core.Version // filled when Query.Expand is set, newest first
}

// SearchResult carries the hits and what the answer covers.
type SearchResult struct {
	Hits []Hit
	// Truncated is set when more hits matched than Limit.
	Truncated bool
	// Indexed and Total count snapshots covered versus in the repository;
	// Unindexed lists those the answer does not cover.
	Indexed, Total int
	Unindexed      []string
}

// globRE turns a glob into an anchored case-insensitive regexp; '*' and '?'
// also cross '/' so path mode behaves as users expect.
func globRE(g string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("(?is)^")
	for i := 0; i < len(g); i++ {
		switch c := g[i]; c {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		case '[':
			j := strings.IndexByte(g[i:], ']')
			if j < 2 {
				b.WriteString(`\[`)
				continue
			}
			set := g[i+1 : i+j]
			if strings.HasPrefix(set, "!") {
				set = "^" + set[1:]
			}
			b.WriteString("[" + strings.ReplaceAll(set, `\`, `\\`) + "]")
			i += j
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

func hasWildcard(s string) bool { return strings.ContainsAny(s, "*?[") }

func likeEscape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// rankOf orders exact (0), prefix (1), substring (2) matches.
func rankOf(q Query, re *regexp.Regexp, target string) int {
	if re != nil {
		return 0
	}
	t, x := strings.ToLower(target), strings.ToLower(q.Text)
	switch {
	case t == x:
		return 0
	case strings.HasPrefix(t, x):
		return 1
	}
	return 2
}

// Search runs q against the complete snapshots in repo (the repository's
// snapshot list, used to report coverage).
func (s *Store) Search(ctx context.Context, q Query, repo []core.Snapshot) (SearchResult, error) {
	if q.Text == "" {
		return SearchResult{}, fmt.Errorf("search: empty query")
	}
	if q.Limit <= 0 {
		q.Limit = 100
	}
	var re *regexp.Regexp
	if hasWildcard(q.Text) {
		var err error
		if re, err = globRE(q.Text); err != nil {
			return SearchResult{}, fmt.Errorf("search: bad pattern: %w", err)
		}
	}
	drift, err := s.Drift(ctx, repo)
	if err != nil {
		return SearchResult{}, err
	}
	res := SearchResult{Total: len(repo)}
	for _, sn := range drift.Unindexed {
		res.Unindexed = append(res.Unindexed, sn.Name)
	}
	res.Indexed = len(repo) - len(drift.Unindexed)

	conn, err := s.db.Conn(ctx)
	if err != nil {
		return res, err
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS hit(id INTEGER PRIMARY KEY)`); err != nil {
		return res, err
	}
	defer func() { _, _ = conn.ExecContext(context.WithoutCancel(ctx), `DROP TABLE IF EXISTS hit`) }()
	if _, err := conn.ExecContext(ctx, `DELETE FROM hit`); err != nil {
		return res, err
	}
	col := "basename"
	if q.PathMode {
		col = "path"
	}
	if re == nil {
		_, err = conn.ExecContext(ctx, `INSERT INTO hit SELECT id FROM paths WHERE path<>'' AND `+col+` LIKE ? ESCAPE '\'`, "%"+likeEscape(q.Text)+"%")
		if err != nil {
			return res, err
		}
	} else if err := fillGlob(ctx, conn, col, re); err != nil {
		return res, err
	}
	if !q.filtersOccurrences() {
		if err := trimToLimit(ctx, conn, q, re); err != nil {
			return res, err
		}
	}
	return s.collect(ctx, conn, q, re, res)
}

// filtersOccurrences reports whether the query filters on anything that is
// only known after looking at a path's versions.
func (q Query) filtersOccurrences() bool {
	return q.Job != "" || !q.After.IsZero() || !q.Before.IsZero() || q.MinSize > 0 || q.MaxSize != nil || q.LatestOnly || q.DeletedOnly
}

// trimToLimit keeps only the best Limit+1 candidate paths in the hit table
// (ranking depends on the path alone), so the versions of thousands of
// matches never have to be read. The extra one lets the caller report
// truncation.
func trimToLimit(ctx context.Context, conn *sql.Conn, q Query, re *regexp.Regexp) error {
	rows, err := conn.QueryContext(ctx, `SELECT p.id, p.path FROM hit h CROSS JOIN paths p ON p.id=h.id`)
	if err != nil {
		return err
	}
	type cand struct {
		id    int64
		path  string
		rank  int
		depth int
	}
	var cs []cand
	for rows.Next() {
		var c cand
		if err := rows.Scan(&c.id, &c.path); err != nil {
			_ = rows.Close()
			return err
		}
		c.rank, c.depth = rankOf(q, re, q.target(c.path)), depthOf(c.path)
		cs = append(cs, c)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return err
	}
	if len(cs) <= q.Limit+1 {
		return nil
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].rank != cs[j].rank {
			return cs[i].rank < cs[j].rank
		}
		if cs[i].depth != cs[j].depth {
			return cs[i].depth < cs[j].depth
		}
		return cs[i].path < cs[j].path
	})
	if _, err := conn.ExecContext(ctx, `DELETE FROM hit`); err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, c := range cs[:q.Limit+1] {
		if _, err := tx.ExecContext(ctx, `INSERT INTO hit(id) VALUES(?)`, c.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// target is the string a query's rank is judged on.
func (q Query) target(path string) string {
	if q.PathMode {
		return path
	}
	return path[strings.LastIndexByte(path, '/')+1:]
}

func fillGlob(ctx context.Context, conn *sql.Conn, col string, re *regexp.Regexp) error {
	rows, err := conn.QueryContext(ctx, `SELECT id, `+col+` FROM paths WHERE path<>''`) // #nosec G202 -- col is one of two constants
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		var v string
		if err := rows.Scan(&id, &v); err != nil {
			_ = rows.Close()
			return err
		}
		if re.MatchString(v) {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	st, err := tx.PrepareContext(ctx, `INSERT INTO hit(id) VALUES(?)`)
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	for _, id := range ids {
		if _, err := st.ExecContext(ctx, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) collect(ctx context.Context, conn *sql.Conn, q Query, re *regexp.Regexp, res SearchResult) (SearchResult, error) {
	var newest int64 = -1
	if err := func() error {
		is, err := s.Indexed(ctx)
		if err != nil || len(is) == 0 {
			return err
		}
		return conn.QueryRowContext(ctx, `SELECT id FROM snapshots WHERE name=? AND status=?`, is[0].Name, statusComplete).Scan(&newest)
	}(); err != nil {
		return res, err
	}
	rows, err := conn.QueryContext(ctx, `SELECT p.id, s.id, s.name, s.archive_id, s.time, `+nodeCols+`
		FROM hit h CROSS JOIN paths p ON p.id=h.id CROSS JOIN versions v ON v.path_id=p.id CROSS JOIN snapshots s ON s.id=v.snap_id
		WHERE s.status=?`, statusComplete) // CROSS JOIN pins the order: temp table first, then the primary keys
	if err != nil {
		return res, err
	}
	defer func() { _ = rows.Close() }()

	type agg struct {
		occs     []core.Version
		inNewest bool
		match    bool // some occurrence passes the occurrence filters
	}
	byPath := map[int64]*agg{}
	for rows.Next() {
		var pid, sid, st int64
		var sname, aid string
		var n core.Node
		var kind string
		var mt int64
		var imp int
		if err := rows.Scan(&pid, &sid, &sname, &aid, &st, &n.Path, &n.Name, &kind, &n.Size, &mt, &n.Mode, &n.User, &n.Group, &n.LinkTarget, &n.HardlinkOf, &imp); err != nil {
			return res, err
		}
		n.Kind, n.Implicit = core.Kind(kind), imp == 1
		if mt != 0 {
			n.MTime = time.Unix(0, mt).UTC()
		}
		a := byPath[pid]
		if a == nil {
			a = &agg{}
			byPath[pid] = a
		}
		if sid == newest {
			a.inNewest = true
		}
		if !q.occurrenceOK(n, sname) {
			continue
		}
		a.match = true
		a.occs = append(a.occs, core.Version{Snapshot: core.Snapshot{Name: sname, ID: aid, Time: time.Unix(st, 0).UTC()}, Node: n})
	}
	if err := rows.Err(); err != nil {
		return res, err
	}

	var hits []Hit
	for _, a := range byPath {
		if !a.match || (q.LatestOnly && !a.inNewest) || (q.DeletedOnly && a.inNewest) {
			continue
		}
		occs := a.occs
		sort.Slice(occs, func(i, j int) bool { return occs[i].Snapshot.NewerThan(occs[j].Snapshot) })
		h := Hit{Path: occs[0].Node.Path, Kind: occs[0].Node.Kind, Size: occs[0].Node.Size, MTime: occs[0].Node.MTime,
			Snapshots: len(occs), Newest: occs[0].Snapshot, Oldest: occs[len(occs)-1].Snapshot, Deleted: !a.inNewest && newest != -1}
		distinct := map[[2]int64]bool{}
		for _, o := range occs {
			distinct[[2]int64{o.Node.Size, nanos(o.Node.MTime)}] = true
		}
		h.Versions = len(distinct)
		if q.Expand {
			h.Occurrences = occs
		}
		hits = append(hits, h)
	}
	target := func(h Hit) string { return q.target(h.Path) }
	sort.Slice(hits, func(i, j int) bool {
		ri, rj := rankOf(q, re, target(hits[i])), rankOf(q, re, target(hits[j]))
		if ri != rj {
			return ri < rj
		}
		di, dj := depthOf(hits[i].Path), depthOf(hits[j].Path)
		if di != dj {
			return di < dj
		}
		return hits[i].Path < hits[j].Path
	})
	if len(hits) > q.Limit {
		hits, res.Truncated = hits[:q.Limit], true
	}
	res.Hits = hits
	return res, nil
}

// occurrenceOK applies the per-occurrence filters.
func (q Query) occurrenceOK(n core.Node, snapshot string) bool {
	if q.Job != "" && snapshot != q.Job && !strings.HasPrefix(snapshot, q.Job+"-") {
		return false
	}
	if !q.After.IsZero() && (n.MTime.IsZero() || n.MTime.Before(q.After)) {
		return false
	}
	if !q.Before.IsZero() && (n.MTime.IsZero() || n.MTime.After(q.Before)) {
		return false
	}
	if q.MinSize > 0 && n.Size < q.MinSize {
		return false
	}
	if q.MaxSize != nil && n.Size > *q.MaxSize {
		return false
	}
	return true
}
