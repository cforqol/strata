// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/config"
)

func TestCompareListsDifferences(t *testing.T) {
	h, _ := memHarness(t)
	if code := h.run("compare", "s-old", "s-new", "docs"); code != ExitOK {
		t.Fatalf("%d %s", code, h.err.String())
	}
	out := h.out.String()
	for _, want := range []string{"- docs/old.txt", "~ docs/keep.txt", "+ docs/sub/deep.txt", "+ docs/link", "between s-old and s-new"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.ContainsRune(out, 0x1b) {
		t.Errorf("escape character reached the terminal: %q", out)
	}
	h.out.Reset()
	if code := h.run("compare", "s-old", "s-old"); code != ExitOK || !strings.Contains(h.out.String(), "0 difference(s)") {
		t.Fatalf("identical snapshots: %s", h.out.String())
	}
}

func TestCompareJSONAndUsageAndErrors(t *testing.T) {
	h, _ := memHarness(t)
	if code := h.run("--json", "compare", "s-old", "s-mid"); code != ExitOK {
		t.Fatalf("%d %s", code, h.err.String())
	}
	var doc struct {
		Command     string      `json:"command"`
		A           string      `json:"a"`
		B           string      `json:"b"`
		Differences []diffEntry `json:"differences"`
	}
	if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil || doc.Command != "compare" || len(doc.Differences) == 0 {
		t.Fatalf("%v %s", err, h.out.String())
	}
	h.err.Reset()
	if code := h.run("compare", "s-old"); code != ExitConfig || !strings.Contains(h.err.String(), "usage: strata compare") {
		t.Fatalf("usage: %d %s", code, h.err.String())
	}
	if code := h.run("compare", "nope", "s-new"); code == ExitOK {
		t.Fatal("an unknown snapshot must fail")
	}
	if code := h.run("compare", "s-old", "s-new", "no/such/dir"); code != ExitNotFound {
		t.Fatalf("missing path: %d", code)
	}
}

func TestWakeNeedsConfigAndReportsAwake(t *testing.T) {
	h, _ := memHarness(t)
	if code := h.run("wake"); code != ExitConfig || !strings.Contains(h.err.String(), "configuration") {
		t.Fatalf("%d %s", code, h.err.String())
	}
	h.app.cur = Settings{Config: &config.Config{Destination: config.Destination{Host: "nas", WakeTimeout: 1}}}
	h.app.Dial = func(context.Context, string) error { return nil }
	if code := h.app.wakeCmd(context.Background(), nil, nil); code != ExitOK || !strings.Contains(h.out.String(), "awake") {
		t.Fatalf("%d %s", code, h.err.String())
	}
}

// reindex is index --rebuild under another name.
func TestReindexIsIndexRebuild(t *testing.T) {
	h, _ := memHarness(t)
	want := h.run("index", "--rebuild")
	h.out.Reset()
	h.err.Reset()
	if got := h.run("reindex"); got != want {
		t.Fatalf("reindex exit %d, index --rebuild exit %d", got, want)
	}
}
