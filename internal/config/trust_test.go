// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const trustMinimal = "[destination]\nrepo_path = \"/r\"\n"

func TestLoadRefusesAWritableConfigFile(t *testing.T) {
	env := Env{Home: "/home/u", Getenv: func(string) string { return "" }}
	path := filepath.Join(t.TempDir(), "c.toml")
	if err := os.WriteFile(path, []byte(trustMinimal), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, env); err == nil || !strings.Contains(err.Error(), "writable by group or others") {
		t.Fatalf("%v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, env); err != nil && strings.Contains(err.Error(), "writable") {
		t.Fatalf("0644 must be accepted: %v", err)
	}
}

func TestOverlayJobWithoutMainJobIsIgnoredAndReported(t *testing.T) {
	env := Env{Home: "/home/u", Getenv: func(string) string { return "" }}
	cfg := &Config{Jobs: []Job{{Name: "home"}}}
	src := []byte("[[job]]\nname = \"ghost\"\ninclude = [\"/x\"]\n")
	if err := mergeOverlay(cfg, src, "overlay.toml", env); err != nil {
		t.Fatal(err)
	}
	if len(cfg.OverlayOrphans) != 1 || cfg.OverlayOrphans[0] != "ghost" || len(cfg.Jobs[0].Paths) != 0 {
		t.Fatalf("%+v", cfg)
	}
}

func TestTrustCoversOverlayAndFolder(t *testing.T) {
	dir := t.TempDir()
	env := Env{Home: dir, Getenv: func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return dir
		}
		return ""
	}}
	path := filepath.Join(dir, "c.toml")
	if err := os.WriteFile(path, []byte(trustMinimal), 0o600); err != nil {
		t.Fatal(err)
	}
	ov := env.OverlayPath()
	if err := os.MkdirAll(filepath.Dir(ov), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ov, []byte("[[job]]\nname = \"x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ov, 0o666); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path, env); err == nil || !strings.Contains(err.Error(), "overlay file") {
		t.Fatalf("a writable overlay must be refused: %v", err)
	}
	if err := os.Chmod(ov, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o777); err != nil { // #nosec G302 -- test fixture
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	if err := os.Chmod(ov, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path, env)
	if err != nil {
		t.Fatalf("a writable folder is only a warning: %v", err)
	}
	if len(cfg.Warnings) != 1 || !strings.Contains(cfg.Warnings[0], "writable by group or others") {
		t.Fatalf("%v", cfg.Warnings)
	}
}
