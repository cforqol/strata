// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"os"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/config"
)

func TestInitHistoryChoice(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		wantConfig string
		wantOut    string
		wantDest   bool
	}{
		{[]string{"--host", "nas", "--user", "b"}, "append_only = true", "append-only (the default", true},
		{[]string{"--host", "nas", "--user", "b", "--history", "purgeable"}, "append_only = false", "Cost: history is only as safe as this client", false},
		{[]string{"--history", "append-only"}, "append_only = true", "purging a path from history is unavailable", true},
		{nil, "append_only = false", "purgeable (the default", false},
	} {
		h, path := initHarness(t)
		if code := h.run(append([]string{"init", "--repo-path", "/r"}, tc.args...)...); code != ExitOK {
			t.Fatalf("%v: %d %s", tc.args, code, h.err.String())
		}
		text, _ := os.ReadFile(path)
		if !strings.Contains(string(text), tc.wantConfig) || !strings.Contains(h.out.String(), tc.wantOut) {
			t.Errorf("%v:\n%s\n%s", tc.args, text, h.out.String())
		}
		cfg, err := config.Load(path, config.DefaultEnv())
		if err != nil || cfg.Destination.AppendOnly != tc.wantDest {
			t.Errorf("%v: loaded %v %v", tc.args, cfg, err)
		}
	}
	h, _ := initHarness(t)
	if code := h.run("init", "--repo-path", "/r", "--history", "maybe"); code != ExitConfig || !strings.Contains(h.err.String(), "append-only or purgeable") {
		t.Errorf("bad value: %d %s", code, h.err.String())
	}
}
