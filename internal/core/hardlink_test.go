// SPDX-License-Identifier: AGPL-3.0-or-later

package core

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/borgtest"
)

func TestOpenFollowsHardlinkToFirstLink(t *testing.T) {
	src := &fakeSource{entries: map[string][]adapter.Entry{"s": {
		file("a", 4), {Path: "b", Type: adapter.NodeFile, HardlinkOf: "a"},
	}}}
	d := NewDirect(src, nil)
	n, err := d.Resolve(context.Background(), "s", "b")
	if err != nil || n.HardlinkOf != "a" || n.Size != 0 {
		t.Fatalf("%+v %v", n, err)
	}
	rc, err := d.Open(context.Background(), "s", "b")
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := io.ReadAll(rc); string(b) != "content of s:a" {
		t.Fatalf("hardlink must read the first link's content: %q", b)
	}
}

func TestIntegrationHardlinkedFilesAreReadable(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	cl, err := adapter.NewClient(adapter.Config{Bin: fx.Bin, Repo: fx.Repo, Env: fx.Env})
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(root, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a"), []byte("AAA"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(root, "a"), filepath.Join(root, "b")); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := cl.Create(ctx, "s", []string{root}, adapter.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	d := NewDirect(cl, nil)
	rel := strings.TrimPrefix(root, "/")
	for _, name := range []string{"a", "b"} {
		rc, err := d.Open(ctx, "s", rel+"/"+name)
		if err != nil {
			t.Fatal(err)
		}
		if b, err := io.ReadAll(rc); err != nil || string(b) != "AAA" {
			t.Errorf("%s: %q %v", name, b, err)
		}
	}
}
