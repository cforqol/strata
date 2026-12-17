// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cforqol/strata/internal/config"
	"github.com/cforqol/strata/internal/policy"
)

const provKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGQkT1x3m9dP0Zyq5w7eXhYb2s6vLk8nRrCjUo4tFhQp laptop@home"

type provFake struct {
	calls     []string
	files     map[string]string
	snapTaken bool
	shell     bool // the probe is answered by a shell
	fail      string
}

func (f *provFake) run(_ context.Context, argv []string, stdin []byte) ([]byte, error) {
	line := strings.Join(argv, " ")
	f.calls = append(f.calls, line)
	if f.fail != "" && strings.Contains(line, f.fail) {
		return nil, errors.New("denied")
	}
	if argv[0] == "ssh" && strings.Contains(line, "IdentitiesOnly") { // the probe from the client
		if f.shell {
			return []byte(policy.ProbeMarker + "\n"), nil
		}
		return nil, errors.New("exit 1")
	}
	i := 0
	for i < len(argv) && argv[i] != "root@nas.lan" {
		i++
	}
	c := argv[i+1:]
	switch {
	case c[0] == "zfs" && c[1] == "list" && c[2] == "-H" && c[3] == "-t":
		if f.snapTaken {
			return []byte("tank/b/laptop@strata-auto-1\n"), nil
		}
		return nil, nil
	case c[0] == "zfs" && c[1] == "list":
		if f.files["dataset"] != "" {
			return []byte(f.files["dataset"] + "\n"), nil
		}
		return nil, errors.New("no such dataset")
	case c[0] == "zfs" && c[1] == "create":
		f.files["dataset"] = c[len(c)-1]
	case c[0] == "zfs" && c[1] == "get":
		return []byte("/tank/b/laptop\n"), nil
	case c[0] == "getent":
		if u := f.files["user"]; u != "" && u == c[2] {
			return []byte(u + ":x:1:1:strata-backup-account:/home/" + u + ":/bin/sh\n"), nil
		}
		return nil, errors.New("exit 2")
	case c[0] == "useradd":
		f.files["user"] = c[len(c)-1]
	case c[0] == "install" && len(c) > 2 && c[len(c)-2] == "/dev/stdin":
		f.files[c[len(c)-1]] = string(stdin)
	case c[0] == "mv":
		f.files[c[len(c)-1]] = f.files[c[len(c)-2]]
		delete(f.files, c[len(c)-2])
	case c[0] == "tee":
		f.files[c[1]] = string(stdin)
	case c[0] == "cat":
		return []byte(f.files[c[1]]), nil
	case c[0] == "stat":
		return []byte(f.files["user"] + "\n"), nil
	case c[0] == "systemctl" && c[1] == "is-active":
		return []byte("active\n"), nil
	case c[0] == "systemctl" && c[1] == "start":
		f.snapTaken = true
	}
	return nil, nil
}

func provHarness(t *testing.T) (*harness, *provFake, string) {
	t.Helper()
	h := newHarness(nil)
	f := &provFake{files: map[string]string{}}
	h.app.CaptureIn = f.run
	pub := filepath.Join(t.TempDir(), "id.pub")
	if err := os.WriteFile(pub, []byte(provKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return h, f, pub
}

func TestProvisionCommandEndToEnd(t *testing.T) {
	h, f, pub := provHarness(t)
	code := h.run("provision", "--admin", "root@nas.lan", "--dataset-root", "tank/b", "--client", "laptop", "--pubkey-file", pub, "--identity", "/tmp/key")
	if code != ExitOK {
		t.Fatalf("%d\n%s", code, h.err.String())
	}
	out := h.out.String()
	for _, want := range []string{"Server ready", `host = "nas.lan"`, `user = "strata-laptop"`, `repo_path = "/tank/b/laptop/repo"`,
		`dataset = "tank/b/laptop"`, `storage_admin = "root@nas.lan"`, "append_only = true", "strata does not edit it"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if !strings.Contains(h.err.String(), "verify no shell: ok") || !strings.Contains(h.err.String(), "verify key restrictions: ok") {
		t.Errorf("verification pass not reported:\n%s", h.err.String())
	}
	if got := f.files["/home/strata-laptop/.ssh/authorized_keys"]; !strings.HasPrefix(got, `command="borg serve --restrict-to-path /tank/b/laptop/repo --append-only",restrict `) {
		t.Errorf("authorized_keys %q", got)
	}
	for _, c := range f.calls {
		if strings.Contains(c, provKey) {
			t.Errorf("file content must travel on stdin, never in argv: %s", c)
		}
	}
}

func TestProvisionCommandOptionsAndConfigDefaults(t *testing.T) {
	h, f, pub := provHarness(t)
	h.app.LoadConfig = func(string) (*config.Config, error) {
		return &config.Config{Destination: config.Destination{Host: "nas.lan", StorageAdmin: "root@nas.lan", AppendOnly: false},
			Jobs: []config.Job{{Name: "home", Retention: "daily=7 monthly=24"}}}, nil
	}
	// Config says monthly=24 (~744 days): the default 400d storage retention is too short.
	if code := h.run("provision", "--dataset-root", "tank/b", "--client", "laptop", "--pubkey-file", pub); code != ExitRepo || !strings.Contains(h.err.String(), "must be longer than") {
		t.Fatalf("%d %s", code, h.err.String())
	}
	if len(f.calls) != 0 {
		t.Fatalf("a refusal must not touch the server: %v", f.calls)
	}
	h.err.Reset()
	if code := h.run("provision", "--dataset-root", "tank/b", "--client", "laptop", "--pubkey-file", pub, "--storage-retention", "800d", "--account", "backup"); code != ExitOK {
		t.Fatalf("%d %s", code, h.err.String())
	}
	if !strings.Contains(h.out.String(), "append_only = false") || !strings.Contains(h.out.String(), `user = "backup"`) {
		t.Errorf("config defaults (purgeable from the config) not honoured:\n%s", h.out.String())
	}
	if got := f.files["/home/backup/.ssh/authorized_keys"]; strings.Contains(got, "append-only") {
		t.Errorf("purgeable must not carry --append-only: %q", got)
	}
}

func TestProvisionCommandErrors(t *testing.T) {
	h, f, pub := provHarness(t)
	base := []string{"provision", "--admin", "root@nas.lan", "--dataset-root", "tank/b", "--client", "laptop", "--pubkey-file", pub}
	for name, args := range map[string][]string{
		"no args":           {"provision"},
		"extra arg":         append(append([]string{}, base...), "x"),
		"bad history":       append(append([]string{}, base...), "--history", "maybe"),
		"bad retention":     append(append([]string{}, base...), "--storage-retention", "soon"),
		"zero retention":    append(append([]string{}, base...), "--storage-retention", "0d"),
		"bad admin":         {"provision", "--admin", "root nas;x", "--dataset-root", "tank/b", "--client", "laptop", "--pubkey-file", pub},
		"missing key file":  {"provision", "--admin", "root@nas.lan", "--dataset-root", "tank/b", "--client", "laptop", "--pubkey-file", pub + ".nope"},
		"no admin anywhere": {"provision", "--dataset-root", "tank/b", "--client", "laptop", "--pubkey-file", pub},
	} {
		h.err.Reset()
		if code := h.run(args...); code != ExitConfig {
			t.Errorf("%s: %d %s", name, code, h.err.String())
		}
	}
	// A client that is not a valid name is a runtime refusal from the policy layer.
	h.err.Reset()
	if code := h.run("provision", "--admin", "root@nas.lan", "--dataset-root", "tank/b", "--client", "Bad Name", "--pubkey-file", pub); code != ExitRepo {
		t.Errorf("bad client: %d", code)
	}
	if len(f.calls) != 0 {
		t.Errorf("none of the refusals may reach the server: %v", f.calls)
	}
	// An unreadable configuration is not ignored.
	h.app.LoadConfig = func(p string) (*config.Config, error) { return nil, &config.Error{File: p, Msg: "broken"} }
	if code := h.run(base...); code != ExitConfig {
		t.Errorf("broken config: %d", code)
	}
	h.app.LoadConfig = nil
	h2, f2, pub2 := provHarness(t)
	f2.fail = "zfs create"
	if code := h2.run("provision", "--admin", "root@nas.lan", "--dataset-root", "tank/b", "--client", "laptop", "--pubkey-file", pub2); code != ExitRepo || !strings.Contains(h2.err.String(), "dataset") {
		t.Errorf("server failure: %d %s", code, h2.err.String())
	}
	if code := h2.run("provision", "-h"); code != ExitOK || !strings.Contains(h2.out.String(), "usage: strata provision") {
		t.Errorf("help: %d", code)
	}
}

func TestProvisionCommandJSONAndShellProbe(t *testing.T) {
	h, f, pub := provHarness(t)
	f.shell = true
	code := h.run("--json", "provision", "--admin", "root@nas.lan", "--dataset-root", "tank/b", "--client", "laptop", "--pubkey-file", pub, "--identity", "/tmp/key")
	if code != ExitRepo {
		t.Fatalf("a key that opens a shell must fail the run: %d", code)
	}
	var doc struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		Steps []struct{ Name, Status string }
	}
	if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil || doc.OK || !strings.Contains(doc.Error, "no shell") || len(doc.Steps) < 5 {
		t.Fatalf("%v\n%s", err, h.out.String())
	}
}

func TestDefaultCaptureInAndHostOf(t *testing.T) {
	out, err := defaultCaptureIn(context.Background(), []string{"cat"}, []byte("from stdin"))
	if err != nil || string(out) != "from stdin" {
		t.Fatalf("%q %v", out, err)
	}
	if _, err := defaultCaptureIn(context.Background(), []string{"sh", "-c", "echo bad >&2; exit 2"}, nil); err == nil || !strings.Contains(err.Error(), "bad") {
		t.Errorf("%v", err)
	}
	if _, err := defaultCaptureIn(context.Background(), nil, nil); err == nil {
		t.Error("empty command")
	}
	if hostOf("root@nas") != "nas" || hostOf("nas") != "nas" {
		t.Error("hostOf")
	}
	if _, err := readSmall(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("missing file")
	}
	big := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(big, make([]byte, 20<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readSmall(big); err == nil {
		t.Error("a huge file is not a public key")
	}
}
