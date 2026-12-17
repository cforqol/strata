// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGQkT1x3m9dP0Zyq5w7eXhYb2s6vLk8nRrCjUo4tFhQp laptop@home"

// fakeServer plays the administrator side of provisioning.
type fakeServer struct {
	calls     []string
	datasets  map[string]bool
	users     map[string]string
	files     map[string]string
	timers    map[string]string
	snaps     []string
	failOn    string // a command word that fails
	badMount  string
	noSnap    bool
	noNewSnap bool
	symlink   string
	foreign   string // an existing account strata did not create
}

func newServer() *fakeServer {
	return &fakeServer{datasets: map[string]bool{}, users: map[string]string{}, files: map[string]string{}, timers: map[string]string{}}
}

func (f *fakeServer) run(_ context.Context, argv []string, stdin []byte) ([]byte, error) {
	// strip the admin prefix: everything up to and including "root@nas"
	i := 0
	for i < len(argv) && argv[i] != "root@nas" {
		i++
	}
	cmd := argv[i+1:]
	line := strings.Join(cmd, " ")
	f.calls = append(f.calls, line)
	if f.failOn != "" && strings.Contains(line, f.failOn) {
		return nil, errors.New("permission denied")
	}
	switch cmd[0] + " " + cmd[1] {
	case "zfs list":
		if cmd[2] == "-H" && cmd[3] == "-t" {
			if f.noSnap {
				return nil, nil
			}
			return []byte(strings.Join(f.snaps, "\n")), nil
		}
		if f.datasets[cmd[len(cmd)-1]] {
			return []byte(cmd[len(cmd)-1] + "\n"), nil
		}
		return nil, errors.New("dataset does not exist")
	case "zfs create":
		f.datasets[cmd[len(cmd)-1]] = true
	case "zfs get":
		mp := "/" + cmd[len(cmd)-1]
		if f.badMount != "" {
			mp = f.badMount
		}
		return []byte(mp + "\n"), nil
	case "getent passwd":
		if h, ok := f.users[cmd[2]]; ok {
			gecos := "strata-backup-account"
			if cmd[2] == f.foreign {
				gecos = "Alice"
			}
			return []byte(cmd[2] + ":x:1001:1001:" + gecos + ":" + h + ":/bin/sh\n"), nil
		}
		return nil, errors.New("exit 2")
	case "useradd --create-home":
		f.users[cmd[len(cmd)-1]] = "/home/" + cmd[len(cmd)-1]
	case "tee " + cmd[len(cmd)-1]:
	}
	switch cmd[0] {
	case "install":
		if len(cmd) > 2 && cmd[len(cmd)-2] == "/dev/stdin" {
			f.files[cmd[len(cmd)-1]] = string(stdin)
		}
	case "mv":
		src, dst := cmd[len(cmd)-2], cmd[len(cmd)-1]
		f.files[dst] = f.files[src]
		delete(f.files, src)
	case "tee":
		f.files[cmd[1]] = string(stdin)
		if strings.HasSuffix(cmd[1], ".timer") {
			f.timers[cmd[1]] = string(stdin)
		}
	case "cat":
		return []byte(f.files[cmd[1]]), nil
	case "stat":
		for u := range f.users {
			if strings.HasPrefix(cmd[len(cmd)-1], "/") && strings.Contains(strings.Join(f.calls, "|"), "-o "+u+" ") {
				return []byte(u + "\n"), nil
			}
		}
	case "test":
		if f.symlink != "" && cmd[len(cmd)-1] == f.symlink {
			return nil, errors.New("is a symlink")
		}
	case "systemctl":
		if cmd[1] == "is-active" {
			return []byte("active\n"), nil
		}
		if cmd[1] == "start" && !f.noNewSnap {
			f.snaps = append(f.snaps, fmt.Sprintf("tank/backups/laptop@strata-auto-2026010%dT000000Z", len(f.snaps)))
		}
	}
	return nil, nil
}

func goodSpec() ProvisionSpec {
	return ProvisionSpec{
		Admin: []string{"ssh", "-o", "BatchMode=yes", "--", "root@nas"}, DatasetRoot: "tank/backups", Client: "laptop",
		PubKey: testKey, AppendOnly: true, StorageRetention: 400 * 24 * time.Hour, EngineRetentions: []string{"daily=7 weekly=4 monthly=6"},
	}
}

func TestProvisionHappyPath(t *testing.T) {
	srv := newServer()
	var seen []string
	res, err := Provision(context.Background(), srv.run, goodSpec(), func(s ProvisionStep) { seen = append(seen, s.Name+":"+s.Status) })
	if err != nil {
		t.Fatalf("%v\n%v", err, res.Steps)
	}
	if res.Dataset != "tank/backups/laptop" || res.RepoPath != "/tank/backups/laptop/repo" || res.Account != "strata-laptop" {
		t.Errorf("%+v", res)
	}
	want := `command="borg serve --restrict-to-path /tank/backups/laptop/repo --append-only",restrict ` + testKey
	if res.AuthLine != want || srv.files["/home/strata-laptop/.ssh/authorized_keys"] != want+"\n" {
		t.Errorf("authorized_keys:\n%q\nwant\n%q", srv.files["/home/strata-laptop/.ssh/authorized_keys"], want)
	}
	for _, w := range []string{"dataset:ok", "account:ok", "repository directory:ok", "restricted key:ok", "snapshot timer:ok",
		"verify dataset:ok", "verify repository owner:ok", "verify key restrictions:ok", "verify timer active:ok", "verify snapshot job:ok"} {
		if !contains(seen, w) {
			t.Errorf("missing step %q in %v", w, seen)
		}
	}
	if !strings.Contains(srv.files["/etc/systemd/system/strata-snapshot-laptop.timer"], "OnCalendar=daily") ||
		!strings.Contains(srv.files["/usr/local/sbin/strata-snapshot-laptop"], "KEEP_SECONDS=34560000") {
		t.Errorf("timer files: %v", srv.files)
	}
	joined := strings.Join(srv.calls, "\n")
	if !strings.Contains(joined, "zfs create -p -o compression=lz4 -o recordsize=1M -o atime=off tank/backups/laptop") ||
		!strings.Contains(joined, "useradd --create-home --shell /bin/sh") {
		t.Errorf("commands:\n%s", joined)
	}
}

func TestProvisionIsIdempotent(t *testing.T) {
	srv := newServer()
	if _, err := Provision(context.Background(), srv.run, goodSpec(), nil); err != nil {
		t.Fatal(err)
	}
	srv.calls = nil
	res, err := Provision(context.Background(), srv.run, goodSpec(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Steps[0].Status != "skipped" || res.Steps[1].Status != "skipped" {
		t.Errorf("existing dataset and account are reused: %+v", res.Steps[:2])
	}
	for _, c := range srv.calls {
		if strings.HasPrefix(c, "zfs create") || strings.HasPrefix(c, "useradd") {
			t.Errorf("second run created something: %s", c)
		}
	}
}

func TestProvisionRefusesBeforeAnyRemoteCommand(t *testing.T) {
	for name, mod := range map[string]func(*ProvisionSpec){
		"no admin":            func(s *ProvisionSpec) { s.Admin = nil },
		"bad client":          func(s *ProvisionSpec) { s.Client = "Lap Top" },
		"client injection":    func(s *ProvisionSpec) { s.Client = "a;rm" },
		"bad account":         func(s *ProvisionSpec) { s.Account = "Root User" },
		"bad root":            func(s *ProvisionSpec) { s.DatasetRoot = "tank/../x" },
		"root injection":      func(s *ProvisionSpec) { s.DatasetRoot = "tank;reboot" },
		"borg path":           func(s *ProvisionSpec) { s.BorgPath = "borg --evil" },
		"calendar":            func(s *ProvisionSpec) { s.Calendar = "daily\nExecStart=x" },
		"key with options":    func(s *ProvisionSpec) { s.PubKey = `command="sh" ` + testKey },
		"two keys":            func(s *ProvisionSpec) { s.PubKey = testKey + "\n" + testKey },
		"key injection":       func(s *ProvisionSpec) { s.PubKey = strings.Replace(testKey, "laptop@home", `x",command="sh`, 1) },
		"key empty":           func(s *ProvisionSpec) { s.PubKey = "" },
		"retention too short": func(s *ProvisionSpec) { s.StorageRetention = 100 * 24 * time.Hour },
		"retention equal":     func(s *ProvisionSpec) { s.StorageRetention = 6 * 31 * 24 * time.Hour },
		"retention zero":      func(s *ProvisionSpec) { s.StorageRetention = 0 },
		"bad job retention":   func(s *ProvisionSpec) { s.EngineRetentions = []string{"forever"} },
	} {
		srv := newServer()
		s := goodSpec()
		mod(&s)
		if _, err := Provision(context.Background(), srv.run, s, nil); err == nil {
			t.Errorf("%s: must be refused", name)
		}
		if len(srv.calls) != 0 {
			t.Errorf("%s: a refusal must not touch the server: %v", name, srv.calls)
		}
	}
}

func TestProvisionRetentionRule(t *testing.T) {
	for _, tc := range []struct {
		engine []string
		days   int
		ok     bool
	}{
		{[]string{"daily=7"}, 8, true}, {[]string{"daily=7"}, 7, false},
		{[]string{"weekly=4"}, 29, true}, {[]string{"weekly=4"}, 28, false},
		{[]string{"monthly=6"}, 187, true}, {[]string{"monthly=6"}, 186, false},
		{[]string{"yearly=2"}, 733, true}, {[]string{"yearly=2"}, 732, false},
		{[]string{"hourly=48"}, 3, true}, {[]string{"hourly=48"}, 2, false},
		{nil, 400, true}, {nil, 100, false}, // the default retention applies
		{[]string{"daily=7", "monthly=12"}, 373, true}, {[]string{"daily=7", "monthly=12"}, 372, false}, // longest job counts
	} {
		err := ValidateStorageRetention(time.Duration(tc.days)*24*time.Hour, tc.engine)
		if (err == nil) != tc.ok {
			t.Errorf("%v with %d days: %v", tc.engine, tc.days, err)
		}
	}
}

func TestProvisionFailuresAreReported(t *testing.T) {
	for _, on := range []string{"zfs create", "useradd", "install -d -m 0700 -o strata-laptop /tank/backups/laptop/repo", "mv -T -- /home/strata-laptop/.ssh/authorized_keys.strata-new /home/strata-laptop/.ssh/authorized_keys", "daemon-reload", "enable --now"} {
		srv := newServer()
		srv.failOn = on
		res, err := Provision(context.Background(), srv.run, goodSpec(), nil)
		if err == nil || res.Steps[len(res.Steps)-1].Status != "failed" {
			t.Errorf("%s: %v %+v", on, err, res.Steps)
		}
	}
	srv := newServer()
	srv.badMount = "none"
	if _, err := Provision(context.Background(), srv.run, goodSpec(), nil); err == nil || !strings.Contains(err.Error(), "mountpoint") {
		t.Errorf("an unmounted dataset: %v", err)
	}
	srv = newServer()
	srv.noSnap = true
	res, err := Provision(context.Background(), srv.run, goodSpec(), nil)
	if err == nil || !strings.Contains(err.Error(), "snapshot job") {
		t.Errorf("a timer job that takes no snapshot must fail verification: %v", err)
	}
	if res.Steps[len(res.Steps)-1].Name != "verify snapshot job" {
		t.Errorf("%+v", res.Steps)
	}
}

func TestProvisionRefusesToWriteThroughSymlinks(t *testing.T) {
	srv := newServer()
	srv.symlink = "/home/strata-laptop/.ssh/authorized_keys"
	res, err := Provision(context.Background(), srv.run, goodSpec(), nil)
	if err == nil || !strings.Contains(err.Error(), "symbolic link") || res.Steps[len(res.Steps)-1].Status != "failed" {
		t.Fatalf("%v", err)
	}
	if _, ok := srv.files[srv.symlink]; ok {
		t.Error("the file behind a symlink must not be written")
	}
}

func TestProvisionLaterStepFailures(t *testing.T) {
	for _, on := range []string{"install -d -m 0700 -o strata-laptop /home", "install -m 0600 -o strata-laptop", "mv -T", "chmod 0755", "tee /etc/systemd/system", "tee /usr/local/sbin", "systemctl start"} {
		srv := newServer()
		srv.failOn = on
		if _, err := Provision(context.Background(), srv.run, goodSpec(), nil); err == nil {
			t.Errorf("%q: a failing step must fail the run", on)
		}
	}
}

func TestProvisionSnapshotJobMustBeNew(t *testing.T) {
	srv := newServer()
	srv.snaps = []string{"tank/backups/laptop@strata-auto-20250101T000000Z"}
	srv.noNewSnap = true
	if _, err := Provision(context.Background(), srv.run, goodSpec(), nil); err == nil || !strings.Contains(err.Error(), "snapshot job") {
		t.Fatalf("an old snapshot must not satisfy the check: %v", err)
	}
}

func TestProvisionProbe(t *testing.T) {
	srv := newServer()
	s := goodSpec()
	s.Probe = func(context.Context, string) (string, error) { return "", errors.New("exit 1") }
	res, err := Provision(context.Background(), srv.run, s, nil)
	if err != nil || res.Steps[len(res.Steps)-1].Name != "verify no shell" {
		t.Fatalf("a refused command means the key is restricted: %v", err)
	}
	s.Probe = func(context.Context, string) (string, error) {
		return "", errors.New("exit status 255: Permission denied (publickey)")
	}
	srv = newServer()
	if _, err := Provision(context.Background(), srv.run, s, nil); err == nil || !strings.Contains(err.Error(), "no shell") {
		t.Fatalf("a key that cannot even log in proves nothing: %v", err)
	}
	srv = newServer()
	s.Probe = func(context.Context, string) (string, error) { return ProbeMarker + "\n", nil }
	if _, err := Provision(context.Background(), srv.run, s, nil); err == nil || !strings.Contains(err.Error(), "no shell") {
		t.Fatalf("an answering shell must fail verification: %v", err)
	}
}

func TestProvisionPurgeableOmitsAppendOnly(t *testing.T) {
	srv := newServer()
	s := goodSpec()
	s.AppendOnly = false
	s.Account = "backup"
	s.BorgPath = "/usr/local/bin/borg"
	s.Calendar = "*-*-* 03:00"
	res, err := Provision(context.Background(), srv.run, s, nil)
	if err != nil || strings.Contains(res.AuthLine, "append-only") || !strings.HasPrefix(res.AuthLine, `command="/usr/local/bin/borg serve --restrict-to-path /tank/backups/laptop/repo",restrict `) {
		t.Fatalf("%v %s", err, res.AuthLine)
	}
	if !strings.Contains(srv.files["/etc/systemd/system/strata-snapshot-laptop.timer"], "OnCalendar=*-*-* 03:00") {
		t.Error("calendar not applied")
	}
}

func TestParseAuthorizedKey(t *testing.T) {
	if k, err := ParseAuthorizedKey(testKey + "\n"); err != nil || k != testKey {
		t.Fatalf("%q %v", k, err)
	}
	if k, err := ParseAuthorizedKey("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGQkT1x3m9dP0Zyq5w7eXhYb2s6vLk8nRrCjUo4tFhQp"); err != nil || strings.HasSuffix(k, " ") {
		t.Fatalf("%q %v", k, err)
	}
	for _, bad := range []string{"", "ssh-ed25519", "ssh-dss AAAAC3NzaC1lZDI1NTE5AAAAIGQkT1x3m9d", "ssh-ed25519 not*base64*data!!!!!!!!!", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGQkT1x3m9d a b c", "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGQkT1x3m9d c\x00"} {
		if _, err := ParseAuthorizedKey(bad); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

// The timer's script runs for real against a stub zfs: it must snapshot, and
// prune only its own old snapshots.
func TestSnapshotScriptPrunesOnlyOwnOldSnapshots(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "snaps")
	now := time.Now().Unix()
	old, recent := now-40*86400, now-86400
	body := fmt.Sprintf("tank/b@strata-auto-old\t%d\ntank/b@strata-auto-recent\t%d\ntank/b@strata-prepurge-old\t%d\ntank/b@manual-old\t%d\ntank/b/child@strata-auto-old\t%d\n", old, recent, old, old, old)
	if err := os.WriteFile(store, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	stub := `#!/bin/sh
store="` + store + `"
case "$1" in
  snapshot) printf '%s\t%s\n' "$2" "$(date +%s)" >> "$store" ;;
  list) cat "$store" ;;
  destroy) grep -v "^$2	" "$store" > "$store.new" || true; mv "$store.new" "$store" ;;
  *) exit 9 ;;
esac
`
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "zfs"), []byte(stub), 0o700); err != nil { // #nosec G306 -- test stub must be executable
		t.Fatal(err)
	}
	script := filepath.Join(dir, "job.sh")
	if err := os.WriteFile(script, []byte(SnapshotScript("tank/b", 30*24*time.Hour)), 0o700); err != nil { // #nosec G306 -- test script must be executable
		t.Fatal(err)
	}
	cmd := exec.CommandContext(context.Background(), "sh", script) // #nosec G204 -- test
	cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got, _ := os.ReadFile(store)
	text := string(got)
	for _, gone := range []string{"tank/b@strata-auto-old\t"} {
		if strings.Contains(text, gone) {
			t.Errorf("%q should have been pruned:\n%s", gone, text)
		}
	}
	for _, kept := range []string{"tank/b@strata-auto-recent", "tank/b@strata-prepurge-old", "tank/b@manual-old", "tank/b/child@strata-auto-old"} {
		if !strings.Contains(text, kept) {
			t.Errorf("%q must survive:\n%s", kept, text)
		}
	}
	if strings.Count(text, "@strata-auto-2") != 1 {
		t.Errorf("a fresh snapshot must have been taken:\n%s", text)
	}
}

func TestProvisionRefusesAForeignExistingAccount(t *testing.T) {
	srv := newServer()
	srv.users["strata-laptop"] = "/home/strata-laptop"
	srv.foreign = "strata-laptop"
	if _, err := Provision(context.Background(), srv.run, goodSpec(), nil); err == nil || !strings.Contains(err.Error(), "not created by strata") {
		t.Fatalf("want a refusal, got %v", err)
	}
	if len(srv.files) != 0 {
		t.Fatalf("nothing may be written: %v", srv.files)
	}
	for _, line := range []string{"root:x:0:0:strata-backup-account:/root:/bin/sh", "a:x:5:5:x:/h:/bin/sh"} {
		if strataAccount(line) {
			t.Errorf("%q must not count as a strata account", line)
		}
	}
}
