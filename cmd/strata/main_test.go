// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/version"
)

func TestRunVersion(t *testing.T) {
	var out bytes.Buffer
	if code := run([]string{"--version"}, &out); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.HasPrefix(out.String(), "strata "+version.Version()+" ") {
		t.Fatalf("unexpected output %q", out.String())
	}
}

func TestRunUnconfiguredTeaches(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("STRATA_REPO", "")
	t.Setenv("STRATA_CONFIG", "")
	var out bytes.Buffer
	if code := run(nil, &out); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out.String(), "strata init") {
		t.Fatalf("home view must print the setup command, got %q", out.String())
	}
}

func TestMainExitsWithRunCode(t *testing.T) {
	oldExit, oldArgs := exit, os.Args
	defer func() { exit, os.Args = oldExit, oldArgs }()
	code := -1
	exit = func(c int) { code = c }
	os.Args = []string{"strata", "--version"}
	main()
	if code != 0 {
		t.Fatalf("exit code %d", code)
	}
}
