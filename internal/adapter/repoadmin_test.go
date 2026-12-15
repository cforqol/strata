// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/borgtest"
)

func TestInitRepoArgvAndValidation(t *testing.T) {
	fe := &fakeExec{next: canned("", 0, "")}
	c := newTestClient(t, fe, nil)
	if err := c.InitRepo(context.Background(), "none"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fe.calls[0].Argv, " "); got != "borg --log-json init --lock-wait 1 --encryption=none -- /repo" {
		t.Fatalf("argv %q", got)
	}
	if err := c.InitRepo(context.Background(), "rot13"); err == nil {
		t.Fatal("unknown mode accepted")
	}
	if err := c.InitRepo(context.Background(), "repokey-blake2"); !errors.Is(err, KindAuth) {
		t.Fatalf("encrypted init without passphrase: %v", err)
	}
	if len(fe.calls) != 1 {
		t.Fatal("borg must not run when validation fails")
	}
}

func TestExportKeyArgvAndValidation(t *testing.T) {
	fe := &fakeExec{next: canned("", 0, "")}
	c := newTestClient(t, fe, nil)
	dest := filepath.Join(t.TempDir(), "key backup.txt")
	if err := c.ExportKey(context.Background(), dest); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(fe.calls[0].Argv, "\x00"); got != strings.Join([]string{"borg", "--log-json", "key", "export", "--lock-wait", "1", "--", "/repo", dest}, "\x00") {
		t.Fatalf("argv %q", fe.calls[0].Argv)
	}
	if err := os.WriteFile(dest, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "a\x00b", dest} {
		if err := c.ExportKey(context.Background(), bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	if len(fe.calls) != 1 {
		t.Fatal("borg ran despite validation failure")
	}
}

func TestIntegrationInitAndExportKey(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	pw := filepath.Join(base, "pw")
	if err := os.WriteFile(pw, []byte("init pass\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fx := borgtest.New(t) // only for the binary and a private BORG_BASE_DIR
	c, err := NewClient(Config{Bin: fx.Bin, Repo: filepath.Join(base, "new repo"), Env: fx.Env, Passphrase: Passphrase{File: pw}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := c.ListArchives(ctx); !errors.Is(err, KindNotFound) {
		t.Fatalf("repo must not exist yet: %v", err)
	}
	if err := c.InitRepo(ctx, "repokey-blake2"); err != nil {
		t.Fatal(err)
	}
	l, err := c.ListArchives(ctx)
	if err != nil || l.Repo.Encryption != "repokey-blake2" {
		t.Fatalf("%+v %v", l, err)
	}
	if err := c.InitRepo(ctx, "repokey-blake2"); err == nil {
		t.Fatal("init over an existing repository must fail")
	}
	key := filepath.Join(base, "key.txt")
	if err := c.ExportKey(ctx, key); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(key); err != nil || st.Size() == 0 || st.Mode().Perm()&0o077 != 0 {
		t.Fatalf("exported key: %v %v", st, err)
	}
	if err := c.ExportKey(ctx, key); err == nil {
		t.Fatal("existing key file overwritten")
	}
}
