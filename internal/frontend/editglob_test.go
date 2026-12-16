// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"strings"
	"testing"
)

// A folder called "[x]" must be excluded literally, not as a character class.
func TestRmEscapesGlobCharactersInPaths(t *testing.T) {
	e := newEditEnv(t, "home")
	if code := e.run("rm", "/data/[x]*"); code != ExitOK {
		t.Fatalf("%d %s", code, e.h.err.String())
	}
	cfg, err := e.h.app.LoadConfig(e.cfgFile)
	if err != nil {
		t.Fatal(err)
	}
	if !contains(cfg.Jobs[0].Exclude, "/data/[[]x]["+"*]") {
		t.Fatalf("exclusion must be escaped: %v", cfg.Jobs[0].Exclude)
	}
	if code := e.run("rm", "/data/[x]*"); code != ExitOK || !strings.Contains(e.h.out.String(), "already does not protect") {
		t.Errorf("the escaped form must be recognized on repeat: %d %s", code, e.h.out.String())
	}
	if code := e.run("add", "/data/[x]*"); code != ExitOK || !strings.Contains(e.h.out.String(), "protects again") {
		t.Errorf("re-adding removes the escaped exclusion: %d %s", code, e.h.out.String())
	}
	if escapeGlob("a?b*c[d]") != "a[?]b[*]c[[]d]" {
		t.Errorf("%q", escapeGlob("a?b*c[d]"))
	}
}
