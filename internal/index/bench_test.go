// SPDX-License-Identifier: AGPL-3.0-or-later

package index

import (
	"context"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/cforqol/strata/internal/adapter"
)

// BenchmarkIndexSnapshot measures indexing throughput: 50,000 entries.
func BenchmarkIndexSnapshot(b *testing.B) {
	f := newFake()
	var es []adapter.Entry
	for d := 0; d < 20; d++ {
		dn := "d" + strconv.Itoa(d)
		es = append(es, de(dn))
		for i := 0; i < 2500; i++ {
			es = append(es, fe(dn+"/f"+strconv.Itoa(i), int64(i), 1))
		}
	}
	f.entries["job-a"] = es
	sn := snaps(f)[2]
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s, err := Open(filepath.Join(b.TempDir(), "x.sqlite"), nil)
		if err != nil {
			b.Fatal(err)
		}
		_, _ = s.Bind(context.Background(), "r")
		if _, err := s.IndexSnapshot(context.Background(), f, sn); err != nil {
			b.Fatal(err)
		}
		_ = s.Close()
	}
}
