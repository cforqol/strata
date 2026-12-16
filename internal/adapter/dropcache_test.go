// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/borgtest"
)

func TestIntegrationDropLocalCacheAfterStorageRollback(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	ts := time.Date(2024, 11, 20, 12, 0, 0, 0, time.UTC)
	fx.Archive("a", ts, map[string]string{"x": "x"})
	c := clientFor(t, fx, nil)
	ctx := context.Background()
	id, err := c.RepositoryID(ctx)
	if err != nil || id == "" {
		t.Fatalf("id %q %v", id, err)
	}
	saved := filepath.Join(t.TempDir(), "saved")
	if out, err := exec.CommandContext(ctx, "cp", "-a", fx.Repo, saved).CombinedOutput(); err != nil { // #nosec G204 -- test
		t.Fatalf("%v %s", err, out)
	}
	fx.Archive("b", ts.Add(time.Hour), map[string]string{"y": "y"})
	if _, err := c.ListArchives(ctx); err != nil {
		t.Fatal(err)
	}
	// A storage rollback: the repository goes back in time.
	if err := os.RemoveAll(fx.Repo); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, "cp", "-a", saved, fx.Repo).CombinedOutput(); err != nil { // #nosec G204 -- test
		t.Fatalf("%v %s", err, out)
	}
	if _, err := c.ListArchives(ctx); err == nil {
		t.Skip("this borg does not notice the rollback; nothing to reset")
	}
	if err := c.DropLocalCache(ctx, id); err != nil {
		t.Fatal(err)
	}
	l, err := c.ListArchives(ctx)
	if err != nil || len(l.Archives) != 1 {
		t.Fatalf("after dropping the cache: %v %+v", err, l)
	}
}

func TestDropLocalCacheValidatesAndResolvesDirs(t *testing.T) {
	base := t.TempDir()
	c, err := NewClient(Config{Repo: "/r", Bin: "borg", Env: []string{"BORG_BASE_DIR=" + base}})
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "../x", "ABC", "zz", "a/b", "12"} {
		if c.DropLocalCache(context.Background(), bad) == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
	cache, sec := c.localDirs()
	if cache != base+"/.cache/borg" || sec != base+"/.config/borg/security" {
		t.Errorf("%s %s", cache, sec)
	}
	c2, _ := NewClient(Config{Repo: "/r", Bin: "borg", Env: []string{"BORG_CACHE_DIR=/c", "BORG_SECURITY_DIR=/s"}})
	if cache, sec = c2.localDirs(); cache != "/c" || sec != "/s" {
		t.Errorf("%s %s", cache, sec)
	}
	c3, _ := NewClient(Config{Repo: "/r", Bin: "borg", Env: []string{"XDG_CACHE_HOME=/xc", "XDG_CONFIG_HOME=/xg"}})
	if cache, sec = c3.localDirs(); cache != "/xc/borg" || sec != "/xg/borg/security" {
		t.Errorf("%s %s", cache, sec)
	}
	c4, _ := NewClient(Config{Repo: "/r", Bin: "borg", Env: []string{"BORG_CONFIG_DIR=/cfg", "HOME=/h"}})
	if cache, sec = c4.localDirs(); cache != "/h/.cache/borg" || sec != "/cfg/security" {
		t.Errorf("%s %s", cache, sec)
	}
	// Missing directories are fine: nothing to forget.
	if err := c.DropLocalCache(context.Background(), strings.Repeat("a", 64)); err != nil {
		t.Errorf("%v", err)
	}
}
