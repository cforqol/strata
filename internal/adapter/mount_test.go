// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/borgtest"
)

func TestMountArgvAndValidation(t *testing.T) {
	ctx := context.Background()
	fe := &fakeExec{next: canned("", 0, "")}
	c := newTestClient(t, fe, nil)
	if err := c.Mount(ctx, "snap one", "/mnt/x"); err != nil {
		t.Fatal(err)
	}
	if want := strings.Join([]string{"borg", "--log-json", "mount", "--lock-wait", "1", "--", "/repo::snap one", "/mnt/x"}, "\x00"); argvOf(fe) != want {
		t.Fatalf("mount argv %q", fe.calls[0].Argv)
	}
	fe2 := &fakeExec{next: canned("", 0, "")}
	if err := newTestClient(t, fe2, nil).Mount(ctx, "", "/mnt/x"); err != nil || fe2.calls[0].Argv[len(fe2.calls[0].Argv)-2] != "/repo" {
		t.Fatalf("all snapshots mount the bare repository: %v %q", err, fe2.calls[0].Argv)
	}
	fe3 := &fakeExec{next: canned("", 0, "")}
	if err := newTestClient(t, fe3, nil).Unmount(ctx, "/mnt/x"); err != nil {
		t.Fatal(err)
	}
	if want := strings.Join([]string{"borg", "--log-json", "umount", "--lock-wait", "1", "--", "/mnt/x"}, "\x00"); argvOf(fe3) != want {
		t.Fatalf("umount argv %q", fe3.calls[0].Argv)
	}
	for _, bad := range []string{"", "-o", "a\x00b"} {
		if c.Mount(ctx, "a", bad) == nil || c.Unmount(ctx, bad) == nil {
			t.Errorf("mount point %q must be rejected", bad)
		}
	}
	for _, bad := range []string{"a/b", "a\x00"} {
		if c.Mount(ctx, bad, "/mnt/x") == nil {
			t.Errorf("snapshot %q must be rejected", bad)
		}
	}
	if len(fe.calls) != 1 {
		t.Errorf("rejected input must not start borg: %d calls", len(fe.calls))
	}
}

// With real borg and FUSE: mount one snapshot, read a file, unmount. Skipped
// where FUSE is not usable.
func TestIntegrationMountAndUnmount(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	fx.Archive("snap", time.Date(2024, 11, 20, 12, 0, 0, 0, time.UTC), map[string]string{"docs/a.txt": "alpha"})
	c := clientFor(t, fx, nil)
	mp := t.TempDir()
	ctx := context.Background()
	if err := c.Mount(ctx, "snap", mp); err != nil {
		t.Skipf("borg cannot mount here (FUSE unavailable?): %v", err)
	}
	defer func() { _ = c.Unmount(ctx, mp) }()
	b, err := os.ReadFile(filepath.Join(mp, "docs", "a.txt"))
	if err != nil || string(b) != "alpha" {
		t.Fatalf("%q %v", b, err)
	}
	if err := c.Unmount(ctx, mp); err != nil {
		t.Fatal(err)
	}
	if es, _ := os.ReadDir(mp); len(es) != 0 {
		t.Errorf("mount point not empty after unmount: %v", es)
	}
}
