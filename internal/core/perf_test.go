// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"context"
	"crypto/rand"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/borgtest"
)

// Performance targets of plan 15 for the direct (unindexed) core, asserted
// only when STRATA_PERF=1 (CI runs them in a dedicated job) because building
// the fixtures takes tens of seconds; the benchmarks below always work with
// `go test -bench`. See docs/adr/0012-performance-targets.md for how the
// targets are interpreted.
//
//	List a directory, unindexed, 50k files in the archive   < 3 s
//	Stream a large file                                      at line rate
//
// STRATA_PERF_SLACK multiplies the time budget for slow shared runners.
const (
	perfFiles       = 50_000
	perfListBudget  = 3 * time.Second
	perfStreamBytes = 256 << 20
	// perfStreamRatio is the share of raw `borg extract --stdout` throughput the
	// stream must reach: "line rate" for a tool wrapping borg means adding no
	// measurable overhead on top of it.
	perfStreamRatio = 0.8
)

func perfEnabled() bool { return os.Getenv("STRATA_PERF") == "1" }

func perfSlack() float64 {
	if v, err := strconv.ParseFloat(os.Getenv("STRATA_PERF_SLACK"), 64); err == nil && v >= 1 {
		return v
	}
	return 1
}

type perfRepo struct {
	d    *Direct
	fx   *borgtest.Fixture
	snap string
	rel  string // archive path of the fixture tree
}

// perfFixture creates a repository with perfFiles small files spread over 50
// directories (1000 files each) and, when bigBytes > 0, one large random file.
func perfFixture(tb testing.TB, bigBytes int) perfRepo {
	tb.Helper()
	fx := borgtest.New(tb)
	src := filepath.Join(tb.TempDir(), "tree")
	for i := 0; i < perfFiles; i++ {
		dir := filepath.Join(src, "dir"+strconv.Itoa(i%50))
		if i < 50 {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				tb.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, "file"+strconv.Itoa(i)+".txt"), []byte("x"), 0o600); err != nil {
			tb.Fatal(err)
		}
	}
	if bigBytes > 0 {
		f, err := os.Create(filepath.Join(src, "big.bin")) // #nosec G304 -- test path
		if err != nil {
			tb.Fatal(err)
		}
		if _, err := io.CopyN(f, rand.Reader, int64(bigBytes)); err != nil {
			tb.Fatal(err)
		}
		if err := f.Close(); err != nil {
			tb.Fatal(err)
		}
	}
	cl, err := adapter.NewClient(adapter.Config{Bin: fx.Bin, Repo: fx.Repo, Env: fx.Env})
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := cl.Create(context.Background(), "perf", []string{src}, adapter.CreateOptions{}); err != nil {
		tb.Fatal(err)
	}
	return perfRepo{d: NewDirect(cl, nil), fx: fx, snap: "perf", rel: strings.TrimPrefix(src, "/")}
}

func TestPerfTargets(t *testing.T) {
	if !perfEnabled() {
		t.Skip("set STRATA_PERF=1 to run the plan-15 performance targets")
	}
	r := perfFixture(t, perfStreamBytes)
	ctx := context.Background()
	budget := time.Duration(float64(perfListBudget) * perfSlack())

	start := time.Now()
	kids, err := r.d.Children(ctx, r.snap, r.rel+"/dir7")
	dirTime := time.Since(start)
	if err != nil || len(kids) != perfFiles/50 {
		t.Fatalf("%d entries, %v", len(kids), err)
	}
	t.Logf("list one directory (%d files) of a %d-file archive: %v (budget %v)", len(kids), perfFiles, dirTime, budget)
	if dirTime > budget {
		t.Errorf("directory listing took %v, budget %v", dirTime, budget)
	}

	// Informational: the top of the tree needs a scan of the whole archive.
	start = time.Now()
	if _, err := r.d.Children(ctx, r.snap, r.rel); err != nil {
		t.Fatal(err)
	}
	t.Logf("list the tree root (scans all %d files): %v (the index removes this cost in 0.3.0)", perfFiles, time.Since(start))

	// Baseline: borg's own extraction speed (whole process), then ours through
	// the core. Open resolves the node first, which costs a scan of the archive
	// items (the index removes it); that latency is reported separately and the
	// throughput is measured on the bytes after the first megabyte.
	base := rawExtractSeconds(t, r)
	start = time.Now()
	rc, err := r.d.Open(ctx, r.snap, r.rel+"/big.bin")
	if err != nil {
		t.Fatal(err)
	}
	head, err := io.CopyN(io.Discard, rc, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	openLatency := time.Since(start)
	start = time.Now()
	rest, err := io.Copy(io.Discard, rc)
	_ = rc.Close()
	if err != nil || head+rest != perfStreamBytes {
		t.Fatalf("streamed %d of %d: %v", head+rest, perfStreamBytes, err)
	}
	ours := time.Since(start).Seconds()
	rawRate, ourRate := mib(perfStreamBytes)/base, mib(rest)/ours
	t.Logf("open latency %v; stream %.1f MiB/s through strata vs %.1f MiB/s raw borg (ratio %.2f)", openLatency, ourRate, rawRate, ourRate/rawRate)
	if ourRate/rawRate < perfStreamRatio {
		t.Errorf("stream reaches %.0f%% of raw borg throughput, need %.0f%%", 100*ourRate/rawRate, 100*perfStreamRatio)
	}
}

func mib(n int64) float64 { return float64(n) / (1 << 20) }

// rawExtractSeconds times `borg extract --stdout` with no strata code involved.
func rawExtractSeconds(t *testing.T, r perfRepo) float64 {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), r.fx.Bin, "extract", "--stdout", r.fx.Repo+"::"+r.snap, "pp:"+r.rel+"/big.bin") // #nosec G204 -- test
	cmd.Env = append(os.Environ(), r.fx.Env...)
	cmd.Stdout = io.Discard
	start := time.Now()
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return time.Since(start).Seconds()
}

func BenchmarkChildren50kFiles(b *testing.B) {
	r := perfFixture(b, 0)
	ctx := context.Background()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := r.d.Children(ctx, r.snap, r.rel+"/dir7"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkStream(b *testing.B) {
	r := perfFixture(b, perfStreamBytes)
	ctx := context.Background()
	b.SetBytes(perfStreamBytes)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rc, err := r.d.Open(ctx, r.snap, r.rel+"/big.bin")
		if err != nil {
			b.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, rc); err != nil {
			b.Fatal(err)
		}
		_ = rc.Close()
	}
}
