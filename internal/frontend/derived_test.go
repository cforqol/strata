// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/adapter"
)

// ADR 0017: every file strata derives (the search index, the run record) is
// disposable. Deleting all of them must leave every command working; only
// the overlay and the configuration are precious, and both are plain text.
func TestIntegrationDeletingDerivedFilesLosesNothing(t *testing.T) {
	t.Parallel()
	e := newJobEnv(t)
	h := e.h
	idx := filepath.Join(filepath.Dir(e.state), "idx.sqlite")
	if code := h.run("run", "--name", "base", e.src); code != ExitOK {
		t.Fatalf("run: %d %s", code, h.err.String())
	}
	if code := h.run("index"); code != ExitOK {
		t.Fatalf("index: %d %s", code, h.err.String())
	}
	if code := h.run("run", "--job", "docs"); code != ExitOK {
		t.Fatalf("run job: %d %s", code, h.err.String())
	}
	if _, err := os.Stat(e.state); err != nil {
		t.Fatalf("run record expected: %v", err)
	}
	rel := strings.TrimPrefix(filepath.Join(e.src, "docs"), "/")
	for _, f := range []string{idx, idx + "-wal", idx + "-shm", idx + ".lock", e.state} {
		_ = os.Remove(f)
	}
	for _, args := range [][]string{{"list"}, {"ls", rel}, {"status"}, {"find", "a.txt"}, {"history", rel + "/a.txt"}, {"diagnose"}, {"index", "--status"}} {
		h.out.Reset()
		h.err.Reset()
		code := h.run(args...)
		if code != ExitOK && code != ExitPartial {
			t.Errorf("%v after deleting derived files: %d\n%s", args, code, h.err.String())
		}
	}
	if code := h.run("run", "--job", "docs"); code != ExitOK && code != ExitPartial {
		t.Errorf("run after deleting derived files: %d %s", code, h.err.String())
	}
	if _, err := os.Stat(e.state); err != nil {
		t.Errorf("run record should be recreated: %v", err)
	}
}

func TestSanitizeNameStripsDirectionalOverrides(t *testing.T) {
	if got := sanitizeName("invoice\u202efdp.exe\u200b"); strings.ContainsAny(got, "\u202e\u200b") {
		t.Fatalf("%q", got)
	}
}

func TestClassifyTimeoutIsUnreachable(t *testing.T) {
	for _, err := range []error{context.DeadlineExceeded, fmt.Errorf("wrapped: %w", context.DeadlineExceeded), &adapter.Error{Kind: adapter.KindTimeout}} {
		if code, _ := classify(err); code != ExitUnreachable {
			t.Errorf("%v: exit %d", err, code)
		}
	}
}
