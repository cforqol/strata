// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"bytes"
	"context"
	"os"
	"testing"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/core"
)

// A purged secret's path must not survive in the index file (plan 9.3 step 7).
func TestScrubRemovesDeletedPathsFromTheFile(t *testing.T) {
	ctx := context.Background()
	f := newFake()
	const secret = "home/.ssh/id_unique_secret_name"
	f.entries["job-a"] = append(f.entries["job-a"], fe(secret, 3, 1))
	s := openStore(t)
	indexAll(t, s, f)
	read := func() []byte {
		var all []byte
		for _, suf := range []string{"", "-wal"} {
			b, _ := os.ReadFile(s.path + suf)
			all = append(all, b...)
		}
		return all
	}
	if !bytes.Contains(read(), []byte(secret)) {
		t.Skip("secret not visible in the file before the purge; nothing to prove")
	}
	// The secret's snapshot is rewritten (new archive id), as after a purge.
	f.entries["job-a"] = f.entries["job-a"][:len(f.entries["job-a"])-1]
	var repo []core.Snapshot
	for _, sn := range snaps(f) {
		if sn.Name == "job-a" {
			sn.ID = "rewritten"
		}
		repo = append(repo, sn)
	}
	f.archives[0] = adapter.ArchiveInfo{Name: "job-a", ID: "rewritten", Time: ts(10)}
	if _, err := s.Sync(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if err := s.Scrub(ctx); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(read(), []byte(secret)) {
		t.Fatal("the purged path is still readable in the index file")
	}
}
