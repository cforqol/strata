// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"
	"io"
	"reflect"
	"testing"

	"github.com/cforqol/strata/internal/core"
)

// When the index cannot be bound or used, every answer comes from the repository.
func TestFSFallsThroughWhenTheIndexIsUnusable(t *testing.T) {
	ctx := context.Background()
	for name, setup := range map[string]func() (*fake, *Store){
		"no repository id": func() (*fake, *Store) { f := newFake(); f.repoID = ""; return f, openStore(t) },
		"closed store": func() (*fake, *Store) {
			f := newFake()
			s := openStore(t)
			_ = s.Close()
			return f, s
		},
	} {
		f, s := setup()
		direct := core.NewDirect(f, nil)
		ifs := NewFS(s, direct, nil)
		if err := ifs.Ready(ctx); name == "no repository id" && err == nil {
			t.Errorf("%s: an unbindable index must report an error", name)
		}
		got, err := ifs.Snapshots(ctx)
		if err != nil || len(got) != 3 {
			t.Fatalf("%s: %v %v", name, got, err)
		}
		wn, _ := direct.Resolve(ctx, "job-a", "docs")
		if gn, err := ifs.Resolve(ctx, "job-a", "docs"); err != nil || !reflect.DeepEqual(wn, gn) {
			t.Errorf("%s Resolve: %+v %v", name, gn, err)
		}
		wc, _ := direct.Children(ctx, "job-a", "docs")
		if gc, err := ifs.Children(ctx, "job-a", "docs"); err != nil || !reflect.DeepEqual(wc, gc) {
			t.Errorf("%s Children: %+v %v", name, gc, err)
		}
		ws, _ := direct.Subtree(ctx, "job-a", "docs", 2)
		if gs, err := ifs.Subtree(ctx, "job-a", "docs", 2); err != nil || !reflect.DeepEqual(ws, gs) {
			t.Errorf("%s Subtree: %+v %v", name, gs, err)
		}
		if r, err := ifs.Open(ctx, "job-a", "docs/report.txt"); err != nil {
			t.Errorf("%s Open: %v", name, err)
		} else {
			_, _ = io.Copy(io.Discard, r)
			_ = r.Close()
		}
		wv, _ := direct.Versions(ctx, "docs/report.txt", 0)
		if gv, err := ifs.Versions(ctx, "docs/report.txt", 0); err != nil || len(gv.Versions) != len(wv.Versions) {
			t.Errorf("%s Versions: %+v %v", name, gv, err)
		}
		// An unusable index queues nothing: there is nothing to index into.
		if len(ifs.Pending()) != 0 {
			t.Errorf("%s: unexpected pending snapshots", name)
		}
	}
}
