// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"path/filepath"
	"testing"
)

func TestEditOverlayRejectsEntriesTheLoaderWouldRefuse(t *testing.T) {
	path := filepath.Join(t.TempDir(), "overlay.toml")
	for name, fn := range map[string]func(*Overlay){
		"relative include": func(o *Overlay) { o.Job("home", true).Include = []string{"rel/x"} },
		"empty include":    func(o *Overlay) { o.Job("home", true).Include = []string{""} },
		"empty exclude":    func(o *Overlay) { o.Job("home", true).Exclude = []string{""} },
	} {
		if err := EditOverlay(path, func(o *Overlay) error { fn(o); return nil }); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	ok := func(o *Overlay) error { o.Job("home", true).Include = []string{"/x", "~/y"}; return nil }
	if err := EditOverlay(path, ok); err != nil {
		t.Fatal(err)
	}
}
