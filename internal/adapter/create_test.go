// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/borgtest"
)

const createJSON = `{"archive":{"name":"n","id":"abc","duration":1.5,"stats":{"nfiles":3,"original_size":10,"compressed_size":8,"deduplicated_size":6}}}`

func TestCreateArgvAndResult(t *testing.T) {
	fe := &fakeExec{next: canned(createJSON, 0, "")}
	c := newTestClient(t, fe, nil)
	hostile := "/home/u/it's $HOME `id`\nx"
	res, err := c.Create(context.Background(), "my snap", []string{hostile, "-rf"}, CreateOptions{OneFileSystem: true})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"borg", "--log-json", "create", "--lock-wait", "1", "--json", "--one-file-system", "--", "/repo::my snap", hostile, "-rf"}
	if strings.Join(fe.calls[0].Argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv %q", fe.calls[0].Argv)
	}
	if res.Name != "n" || res.ID != "abc" || res.Files != 3 || res.OriginalSize != 10 || res.CompressedSize != 8 ||
		res.DedupSize != 6 || res.Duration != 1500*time.Millisecond || res.Warnings {
		t.Fatalf("%+v", res)
	}
	fe = &fakeExec{next: canned(createJSON, 0, "")}
	if _, err := newTestClient(t, fe, nil).Create(context.Background(), "n", []string{"p"}, CreateOptions{}); err != nil ||
		strings.Contains(strings.Join(fe.calls[0].Argv, " "), "--one-file-system") {
		t.Fatalf("one-file-system must be opt-in: %v", err)
	}
}

func TestCreateWarningsAndFailures(t *testing.T) {
	res, err := newTestClient(t, &fakeExec{next: canned(createJSON, 1, "perm denied")}, nil).Create(context.Background(), "n", []string{"p"}, CreateOptions{})
	if err != nil || !res.Warnings {
		t.Fatalf("warning exit must succeed with Warnings: %+v %v", res, err)
	}
	stderr := `{"type":"log_message","levelname":"ERROR","message":"x","msgid":"Repository.InsufficientFreeSpaceError"}`
	if _, err := newTestClient(t, &fakeExec{next: canned("", 2, stderr)}, nil).Create(context.Background(), "n", []string{"p"}, CreateOptions{}); !errors.Is(err, KindCapacity) {
		t.Fatalf("capacity: %v", err)
	}
	for name, out := range map[string]string{
		"junk": "{", "no archive": `{}`, "no stats": `{"archive":{"name":"n","id":"i","duration":1}}`,
		"missing field": `{"archive":{"name":"n","id":"i","duration":1,"stats":{"nfiles":1}}}`,
	} {
		if _, err := newTestClient(t, &fakeExec{next: canned(out, 0, "")}, nil).Create(context.Background(), "n", []string{"p"}, CreateOptions{}); !errors.Is(err, KindProtocol) {
			t.Errorf("%s: %v", name, err)
		}
	}
	c := newTestClient(t, &fakeExec{next: canned(createJSON, 0, "")}, nil)
	for name, a := range map[string]struct {
		n string
		p []string
	}{"empty name": {"", []string{"p"}}, "slash": {"a/b", []string{"p"}}, "nul": {"a\x00", []string{"p"}},
		"no paths": {"n", nil}, "empty path": {"n", []string{""}}, "nul path": {"n", []string{"a\x00"}}} {
		if _, err := c.Create(context.Background(), a.n, a.p, CreateOptions{}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	fe := &fakeExec{next: func(int, context.Context, Cmd) (Process, error) { return nil, errors.New("fork") }}
	if _, err := newTestClient(t, fe, nil).Create(context.Background(), "n", []string{"p"}, CreateOptions{}); err == nil {
		t.Error("start failure swallowed")
	}
}

func TestIntegrationCreateRoundTrip(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	c := clientFor(t, fx, nil)
	src := filepath.Join(t.TempDir(), "my dir it's $x")
	if err := os.MkdirAll(src, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a `b`.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := c.Create(context.Background(), "first", []string{src}, CreateOptions{OneFileSystem: true})
	if err != nil || res.Files < 1 || res.Warnings {
		t.Fatalf("%+v %v", res, err)
	}
	if _, err := c.Create(context.Background(), "first", []string{src}, CreateOptions{}); !errors.Is(err, KindExists) {
		t.Fatalf("duplicate name must be KindExists: %v", err)
	}
	l, err := c.ListArchives(context.Background())
	if err != nil || len(l.Archives) != 1 || l.Archives[0].Name != "first" {
		t.Fatalf("%+v %v", l, err)
	}
	got := walk(t, c, "first", strings.TrimPrefix(src, "/"))
	if e, ok := got[strings.TrimPrefix(filepath.Join(src, "a `b`.txt"), "/")]; !ok || e.Size != 2 {
		t.Fatalf("hostile path not backed up: %v", got)
	}
	// An unreadable file yields borg's warning status: snapshot exists, Warnings set.
	if os.Getuid() == 0 {
		return
	}
	bad := filepath.Join(src, "secret")
	if err := os.WriteFile(bad, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	res, err = c.Create(context.Background(), "second", []string{src}, CreateOptions{})
	if err != nil || !res.Warnings {
		t.Fatalf("expected warnings: %+v %v", res, err)
	}
}
