// SPDX-License-Identifier: AGPL-3.0-or-later

// Package arch holds the automated architectural rules (plan 3.3, ADR 0002).
package arch

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

const modPrefix = "github.com/cforqol/strata/internal/"

// forbidden maps a layer to the layers it must not import.
// Direction: frontend -> policy -> core -> adapter.
var forbidden = map[string][]string{
	"core":    {"policy", "frontend", "config", "index"},
	"adapter": {"core", "policy", "frontend", "config", "index"},
	"policy":  {"frontend", "index"},
	"config":  {"core", "adapter", "policy", "frontend", "index"},
	"index":   {"policy", "frontend", "config"},
}

// importsOf returns layer -> imported internal layer -> importing files.
func importsOf(t *testing.T, internalDir string) map[string]map[string][]string {
	t.Helper()
	res := map[string]map[string][]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(internalDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") {
			return err
		}
		rel, _ := filepath.Rel(internalDir, p)
		layer := strings.Split(filepath.ToSlash(rel), "/")[0]
		f, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, im := range f.Imports {
			path := strings.Trim(im.Path.Value, `"`)
			if !strings.HasPrefix(path, modPrefix) {
				continue
			}
			dep := strings.Split(strings.TrimPrefix(path, modPrefix), "/")[0]
			if res[layer] == nil {
				res[layer] = map[string][]string{}
			}
			res[layer][dep] = append(res[layer][dep], rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func violations(imports map[string]map[string][]string) []string {
	var out []string
	for layer, bad := range forbidden {
		for _, dep := range bad {
			for _, file := range imports[layer][dep] {
				out = append(out, layer+" must not import "+dep+": "+file)
			}
		}
	}
	sort.Strings(out)
	return out
}

func TestLayerDependencyRule(t *testing.T) {
	for _, v := range violations(importsOf(t, "..")) {
		t.Error(v)
	}
}

func TestViolationsDetected(t *testing.T) {
	imp := map[string]map[string][]string{
		"core":    {"policy": {"core-x.go"}},
		"adapter": {"core": {"adapter-y.go"}},
	}
	got := violations(imp)
	if len(got) != 2 || !strings.Contains(got[0], "adapter must not import core") ||
		!strings.Contains(got[1], "core must not import policy") {
		t.Fatalf("violations not detected: %v", got)
	}
	if v := violations(map[string]map[string][]string{"frontend": {"core": {"f.go"}}}); len(v) != 0 {
		t.Fatalf("allowed direction flagged: %v", v)
	}
}

// The test fixture package must never be linked into the program.
func TestProductionCodeDoesNotImportTestFixtures(t *testing.T) {
	fset := token.NewFileSet()
	for _, root := range []string{"..", filepath.Join("..", "..", "cmd")} {
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			if strings.HasPrefix(filepath.ToSlash(p), "../borgtest/") {
				return nil
			}
			f, err := parser.ParseFile(fset, p, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, im := range f.Imports {
				if strings.Contains(im.Path.Value, "internal/borgtest") {
					t.Errorf("%s imports the test fixtures", p)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
