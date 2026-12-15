// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/borgtest"
)

func argvOf(fe *fakeExec) string { return strings.Join(fe.calls[0].Argv, "\x00") }

func TestMaintenanceArgv(t *testing.T) {
	ctx := context.Background()
	fe := &fakeExec{next: canned("", 0, "")}
	c := newTestClient(t, fe, nil)
	if err := c.Prune(ctx, PruneOptions{Prefix: "my*job[1]?-", Daily: 7, Monthly: 6}); err != nil {
		t.Fatal(err)
	}
	want := strings.Join([]string{"borg", "--log-json", "prune", "--lock-wait", "1", "--keep-daily=7", "--keep-monthly=6",
		"--glob-archives=my[*]job[[]1][?]-*", "--", "/repo"}, "\x00")
	if argvOf(fe) != want {
		t.Fatalf("prune argv %q", fe.calls[0].Argv)
	}
	fe2 := &fakeExec{next: canned("", 0, "")}
	if err := newTestClient(t, fe2, nil).Prune(ctx, PruneOptions{Prefix: "home-", TimestampSuffix: true, Daily: 3}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(argvOf(fe2), "--glob-archives=home-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]T[0-9][0-9][0-9][0-9][0-9][0-9]Z\x00") {
		t.Fatalf("anchored glob: %q", fe2.calls[0].Argv)
	}
	for name, fn := range map[string]func(*Client) error{
		"compact": func(c *Client) error { return c.Compact(ctx) },
		"check":   func(c *Client) error { return c.CheckRepository(ctx) },
		"delete":  func(c *Client) error { return c.DeleteArchive(ctx, "a b") },
	} {
		fe := &fakeExec{next: canned("", 0, "")}
		if err := fn(newTestClient(t, fe, nil)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(argvOf(fe), "\x00"+name+"\x00") {
			t.Errorf("%s argv %q", name, fe.calls[0].Argv)
		}
	}
	for name, o := range map[string]PruneOptions{"no rule": {Prefix: "x"}, "negative": {Daily: -1}, "nul": {Daily: 1, Prefix: "a\x00"}} {
		if err := c.Prune(ctx, o); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	for _, bad := range []string{"", "a/b", "a\x00"} {
		if err := c.DeleteArchive(ctx, bad); err == nil {
			t.Errorf("delete %q accepted", bad)
		}
	}
}

func TestCreateOptionsArgv(t *testing.T) {
	fe := &fakeExec{next: canned(createJSON, 0, "")}
	c := newTestClient(t, fe, nil)
	_, err := c.Create(context.Background(), "n", []string{"/p"}, CreateOptions{Compression: "zstd,3",
		Excludes: []string{"*/.cache", "it's"}, ExcludeIfPresent: []string{".nobackup"}})
	if err != nil {
		t.Fatal(err)
	}
	got := argvOf(fe)
	for _, w := range []string{"--compression=zstd,3", "--exclude=*/.cache", "--exclude=it's", "--exclude-if-present=.nobackup"} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in %q", w, fe.calls[0].Argv)
		}
	}
	for name, o := range map[string]CreateOptions{"compression": {Compression: "a\nb"}, "exclude": {Excludes: []string{""}}, "marker": {ExcludeIfPresent: []string{"a/b"}}} {
		if _, err := newTestClient(t, &fakeExec{next: canned(createJSON, 0, "")}, nil).Create(context.Background(), "n", []string{"p"}, o); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestIntegrationPruneCompactCheckDelete(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	base := time.Now().UTC().Add(-100 * 24 * time.Hour)
	for i := 0; i < 5; i++ {
		at := base.Add(time.Duration(i) * 24 * time.Hour)
		fx.Archive("jobA-"+at.Format("20060102T150405Z"), at, map[string]string{"f": "x" + string(rune('a'+i))})
	}
	fx.Archive("jobB-old", base, map[string]string{"f": "b"})
	// A job whose name extends another's must never be pruned by it.
	for i := 0; i < 3; i++ {
		fx.Archive("jobA-2-2024112"+string(rune('1'+i))+"T120000Z", base.Add(time.Duration(i)*time.Hour), map[string]string{"f": "other" + string(rune('a'+i))})
	}
	c := clientFor(t, fx, nil)
	ctx := context.Background()
	names := func() []string {
		l, err := c.ListArchives(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, a := range l.Archives {
			out = append(out, a.Name)
		}
		return out
	}
	if err := c.Prune(ctx, PruneOptions{Prefix: "jobA-", TimestampSuffix: true, Daily: 2}); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(names(), ",")
	if strings.Count(got, "jobA-2-") != 3 {
		t.Fatalf("job jobA-2 lost snapshots to job jobA: %s", got)
	}
	if strings.Count(got, "jobA-") != 5 || !strings.Contains(got, "jobB-old") {
		t.Fatalf("prune must keep 2 of jobA and leave jobB alone: %s", got)
	}
	if err := c.Compact(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.CheckRepository(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteArchive(ctx, "jobB-old"); err != nil || strings.Contains(strings.Join(names(), ","), "jobB-old") {
		t.Fatalf("delete: %v", err)
	}
}
