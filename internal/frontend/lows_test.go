// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/config"
	"github.com/cforqol/strata/internal/core"
)

type tooLarge struct{ *memBackend }

func (tooLarge) Subtree(context.Context, string, string, int) ([]core.Node, error) {
	return nil, core.ErrTooLarge
}

func TestCompareTooLargeSuggestsASmallerScope(t *testing.T) {
	h, mb := memHarness(t)
	h.app.Open = func(Settings, *slog.Logger) (Backend, error) { return tooLarge{mb}, nil }
	if code := h.run("compare", "s-old", "s-new"); code != ExitConfig || !strings.Contains(h.err.String(), "-L") {
		t.Fatalf("%d %s", code, h.err.String())
	}
}

func TestConfigWarningsPrintForEveryCommandButNotJSON(t *testing.T) {
	h, _ := memHarness(t)
	h.app.cur = Settings{Config: &config.Config{Warnings: []string{"folder is open"}, OverlayOrphans: []string{"ghost"}}}
	h.app.warnConfig("status")
	if out := h.err.String(); !strings.Contains(out, "folder is open") || !strings.Contains(out, "ghost") {
		t.Fatalf("%q", out)
	}
	h.err.Reset()
	h.app.json = true
	h.app.warnConfig("status")
	h.app.json = false
	h.app.warnConfig("shell")
	if h.err.Len() != 0 {
		t.Fatalf("no warnings for json or the shell: %q", h.err.String())
	}
}

func TestInitHintsToDropCreateRepoAfterAPartialFailure(t *testing.T) {
	h, _ := initHarness(t)
	h.be.exportErr = &adapter.Error{Kind: adapter.KindAuth, Op: "key-export"}
	key := filepath.Join(t.TempDir(), "k")
	if code := h.run("init", "--repo-path", filepath.Join(t.TempDir(), "r"), "--create-repo", "--export-key", key); code == ExitOK {
		t.Fatal("must fail")
	}
	if !strings.Contains(h.err.String(), "without --create-repo") {
		t.Fatalf("%s", h.err.String())
	}
}
