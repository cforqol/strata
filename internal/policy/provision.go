// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Remote provisioning of the backup server (plan 11.2). Everything runs as
// plain argv through an administrator ssh target; the only text that reaches a
// remote shell is validated against the alphabets below, and file contents
// travel on standard input, never on a command line.

// RemoteRunner runs argv (never a shell string) with stdin and returns its
// standard output.
type RemoteRunner func(ctx context.Context, argv []string, stdin []byte) ([]byte, error)

// ProvisionSpec is everything provisioning needs; Validate checks it before
// any remote command runs.
type ProvisionSpec struct {
	// Admin is the argv prefix that reaches the server as an administrator
	// (for example ["ssh", "-o", "BatchMode=yes", "--", "root@nas"]).
	Admin []string
	// DatasetRoot is the parent dataset; the client's dataset is DatasetRoot/Client.
	DatasetRoot string
	Client      string
	// Account is the dedicated backup account; empty means "strata-" + Client.
	Account string
	// PubKey is the public key line of the client's backup key.
	PubKey string
	// AppendOnly adds --append-only to the forced command (plan 9.4).
	AppendOnly bool
	// BorgPath is the borg executable on the server; empty means "borg".
	BorgPath string
	// StorageRetention is how long the timer keeps its storage snapshots.
	StorageRetention time.Duration
	// EngineRetentions are the retention strings of the configured jobs
	// (plan 11.3 validation); empty means the default retention.
	EngineRetentions []string
	// Calendar is the timer schedule; empty means daily.
	Calendar string
	// Probe optionally checks, from the client, that the installed key cannot
	// open a shell. It returns the key's output when run as a command.
	Probe func(ctx context.Context, account string) (string, error)
}

// ProvisionStep reports one step.
type ProvisionStep struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok, skipped (already in place), failed
	Detail string `json:"detail"`
}

// ProvisionResult is what was set up and what the client needs to know.
type ProvisionResult struct {
	Steps      []ProvisionStep `json:"steps"`
	Dataset    string          `json:"dataset"`
	Mountpoint string          `json:"mountpoint"`
	RepoPath   string          `json:"repo_path"`
	Account    string          `json:"account"`
	AuthLine   string          `json:"authorized_keys_line"`
	Timer      string          `json:"timer"`
}

var (
	provNameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,47}$`)
	provAcctRe   = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	provPathRe   = regexp.MustCompile(`^/[A-Za-z0-9._/-]{1,200}$`)
	provBorgRe   = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,100}$`)
	keyTypeRe    = regexp.MustCompile(`^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)|sk-ssh-ed25519@openssh\.com|sk-ecdsa-sha2-nistp256@openssh\.com)$`)
	keyDataRe    = regexp.MustCompile(`^[A-Za-z0-9+/]{20,1000}={0,2}$`)
	keyCommentRe = regexp.MustCompile(`^[A-Za-z0-9@._-]{0,100}$`)
)

// EngineHorizon is the longest span the retention strings keep snapshots for.
// Months count as 31 days and years as 366, so the bound errs on the long side.
func EngineHorizon(retentions []string) (time.Duration, error) {
	if len(retentions) == 0 {
		retentions = []string{DefaultRetention}
	}
	var longest time.Duration
	for _, s := range retentions {
		if s == "" {
			s = DefaultRetention
		}
		r, err := ParseRetention(s)
		if err != nil {
			return 0, err
		}
		day := 24 * time.Hour
		for _, d := range []time.Duration{
			time.Duration(r.Hourly) * time.Hour, time.Duration(r.Daily) * day, time.Duration(r.Weekly) * 7 * day,
			time.Duration(r.Monthly) * 31 * day, time.Duration(r.Yearly) * 366 * day,
		} {
			longest = max(longest, d)
		}
	}
	return longest, nil
}

// ValidateStorageRetention enforces plan 11.3: storage retention must strictly
// exceed engine retention, or the safety net is thinner than what it protects.
func ValidateStorageRetention(storage time.Duration, engineRetentions []string) error {
	h, err := EngineHorizon(engineRetentions)
	if err != nil {
		return err
	}
	if storage <= h {
		return fmt.Errorf("storage retention %s must be longer than the engine retention horizon %s: "+
			"otherwise the storage snapshots expire before the backups they protect", storage, h)
	}
	return nil
}

// ParseAuthorizedKey checks a public key file's content: exactly one key line,
// no options, nothing that could smuggle in a second entry, and returns the
// canonical "type data comment" form.
func ParseAuthorizedKey(content string) (string, error) {
	content = strings.TrimRight(content, "\r\n")
	if content == "" || strings.ContainsAny(content, "\r\n\x00") {
		return "", errors.New("the public key file must hold exactly one key on one line")
	}
	f := strings.Fields(content)
	if len(f) < 2 || len(f) > 3 {
		return "", errors.New("the public key must look like: ssh-ed25519 AAAA... comment (no options in front)")
	}
	if !keyTypeRe.MatchString(f[0]) {
		return "", fmt.Errorf("%q is not a supported public key type (a line starting with options is refused: strata adds the restrictions itself)", Excerpt(f[0]))
	}
	if !keyDataRe.MatchString(f[1]) {
		return "", errors.New("the public key data is not valid base64")
	}
	comment := ""
	if len(f) == 3 {
		comment = f[2]
		if !keyCommentRe.MatchString(comment) {
			return "", errors.New("the key comment may only contain letters, digits and @ . _ -")
		}
	}
	return strings.TrimSpace(f[0] + " " + f[1] + " " + comment), nil
}

func (s ProvisionSpec) account() string {
	if s.Account != "" {
		return s.Account
	}
	return "strata-" + s.Client
}

func (s ProvisionSpec) dataset() string { return s.DatasetRoot + "/" + s.Client }
func (s ProvisionSpec) timer() string   { return "strata-snapshot-" + s.Client }
func (s ProvisionSpec) borg() string {
	if s.BorgPath != "" {
		return s.BorgPath
	}
	return "borg"
}

// Validate refuses everything unsafe before any remote command runs.
func (s ProvisionSpec) Validate() error {
	switch {
	case len(s.Admin) == 0:
		return errors.New("provisioning needs an administrator ssh target (--admin user@host)")
	case !provNameRe.MatchString(s.Client):
		return fmt.Errorf("client name %q: use lowercase letters, digits, - and _ (max 48)", s.Client)
	case !provAcctRe.MatchString(s.account()):
		return fmt.Errorf("account name %q is not a valid system account name", s.account())
	case !zfsWordRe.MatchString(s.DatasetRoot) || strings.Contains(s.DatasetRoot, ".."):
		return fmt.Errorf("dataset root %q is not a valid dataset name", s.DatasetRoot)
	case !provBorgRe.MatchString(s.borg()):
		return fmt.Errorf("borg path %q contains characters that are not allowed", s.borg())
	case s.Calendar != "" && ValidateCalendar(s.Calendar) != nil:
		return ValidateCalendar(s.Calendar)
	}
	if _, err := ParseAuthorizedKey(s.PubKey); err != nil {
		return err
	}
	return ValidateStorageRetention(s.StorageRetention, s.EngineRetentions)
}

// AuthorizedLine is the restricted authorized_keys entry: the key may run only
// the repository service, only inside path, with no shell, pty, port or agent
// forwarding (the "restrict" option turns all of those off).
func AuthorizedLine(borg, path string, appendOnly bool, key string) string {
	cmd := borg + " serve --restrict-to-path " + path
	if appendOnly {
		cmd += " --append-only"
	}
	return `command="` + cmd + `",restrict ` + key
}

// SnapshotScript is the server-side timer job: take a storage snapshot, then
// drop the ones this job took that are older than the retention.
func SnapshotScript(dataset string, keep time.Duration) string {
	return fmt.Sprintf(`#!/bin/sh
# Written by strata provision. Takes a storage snapshot of the dataset and removes the
# strata-auto-* snapshots older than the retention. Other snapshots are never touched.
set -eu
DS='%s'
KEEP_SECONDS=%d
zfs snapshot "$DS@strata-auto-$(date -u +%%Y%%m%%dT%%H%%M%%SZ)"
now=$(date +%%s)
zfs list -H -p -t snapshot -o name,creation -d 1 "$DS" | while read -r name created; do
  case "$name" in
    "$DS"@strata-auto-*)
      if [ "$created" -lt $((now - KEEP_SECONDS)) ]; then zfs destroy "$name"; fi ;;
  esac
done
`, dataset, int64(keep/time.Second))
}

func timerUnits(s ProvisionSpec, script string) (service, timer string) {
	cal := s.Calendar
	if cal == "" {
		cal = "daily"
	}
	service = fmt.Sprintf("[Unit]\nDescription=Storage snapshots of %s for strata\n\n[Service]\nType=oneshot\nExecStart=%s\n", s.dataset(), script)
	timer = fmt.Sprintf("[Unit]\nDescription=Daily storage snapshot of %s for strata\n\n[Timer]\nOnCalendar=%s\nPersistent=true\nRandomizedDelaySec=15m\n\n[Install]\nWantedBy=timers.target\n", s.dataset(), cal)
	return service, timer
}

type provisioner struct {
	s    ProvisionSpec
	run  RemoteRunner
	res  ProvisionResult
	prog func(ProvisionStep)
}

func (p *provisioner) remote(ctx context.Context, stdin string, args ...string) (string, error) {
	out, err := p.run(ctx, append(append([]string{}, p.s.Admin...), args...), []byte(stdin))
	return strings.TrimSpace(string(out)), err
}

func (p *provisioner) step(name, status, detail string) {
	st := ProvisionStep{Name: name, Status: status, Detail: detail}
	p.res.Steps = append(p.res.Steps, st)
	if p.prog != nil {
		p.prog(st)
	}
}

func (p *provisioner) fail(name string, err error) (ProvisionResult, error) {
	p.step(name, "failed", Excerpt(err.Error()))
	return p.res, fmt.Errorf("%s: %w", name, err)
}

// Provision sets the server up and then verifies each step (plan 11.2). It is
// idempotent: what is already in place is reported as skipped, and the key and
// timer files are rewritten to the expected content.
func Provision(ctx context.Context, run RemoteRunner, s ProvisionSpec, progress func(ProvisionStep)) (ProvisionResult, error) {
	if err := s.Validate(); err != nil {
		return ProvisionResult{}, err
	}
	key, _ := ParseAuthorizedKey(s.PubKey)
	p := &provisioner{s: s, run: run, prog: progress}
	acct, ds := s.account(), s.dataset()
	p.res.Dataset, p.res.Account, p.res.Timer = ds, acct, s.timer()

	// Dataset.
	if out, err := p.remote(ctx, "", "zfs", "list", "-H", "-o", "name", ds); err == nil && out == ds {
		p.step("dataset", "skipped", ds+" already exists")
	} else if _, err := p.remote(ctx, "", "zfs", "create", "-p", "-o", "compression=lz4", "-o", "recordsize=1M", "-o", "atime=off", ds); err != nil {
		return p.fail("dataset", err)
	} else {
		p.step("dataset", "ok", ds+" created (lz4, 1M records, no atime)")
	}
	mp, err := p.remote(ctx, "", "zfs", "get", "-H", "-o", "value", "mountpoint", ds)
	if err != nil || !provPathRe.MatchString(mp) || strings.Contains(mp, "..") {
		return p.fail("dataset", fmt.Errorf("the dataset has no usable mountpoint (%q)", Excerpt(mp)))
	}
	p.res.Mountpoint, p.res.RepoPath = mp, mp+"/repo"

	// Account.
	var home string
	if out, err := p.remote(ctx, "", "getent", "passwd", acct); err == nil && out != "" {
		if !strataAccount(out) {
			return p.fail("account", fmt.Errorf("%s already exists and was not created by strata (or is uid 0); refusing to replace its authorized_keys: choose another --account", acct))
		}
		home = passwdHome(out)
		p.step("account", "skipped", acct+" already exists")
	} else {
		if _, err := p.remote(ctx, "", "useradd", "--create-home", "--shell", "/bin/sh", "--comment", "strata-backup-account", acct); err != nil {
			return p.fail("account", err)
		}
		out, err := p.remote(ctx, "", "getent", "passwd", acct)
		if err != nil {
			return p.fail("account", err)
		}
		home = passwdHome(out)
		p.step("account", "ok", acct+" created")
	}
	if !provPathRe.MatchString(home) || strings.Contains(home, "..") {
		return p.fail("account", fmt.Errorf("the account has no usable home directory (%q)", Excerpt(home)))
	}

	// Repository directory, owned by the account and nobody else.
	if _, err := p.remote(ctx, "", "install", "-d", "-m", "0700", "-o", acct, p.res.RepoPath); err != nil {
		return p.fail("repository directory", err)
	}
	p.step("repository directory", "ok", p.res.RepoPath)

	// Restricted key.
	p.res.AuthLine = AuthorizedLine(s.borg(), p.res.RepoPath, s.AppendOnly, key)
	sshDir := home + "/.ssh"
	for _, c := range [][]string{{"install", "-d", "-m", "0700", "-o", acct, sshDir}} {
		if _, err := p.remote(ctx, "", c...); err != nil {
			return p.fail("restricted key", err)
		}
	}
	keyFile := sshDir + "/authorized_keys"
	for _, path := range []string{sshDir, keyFile} {
		if _, err := p.remote(ctx, "", "test", "!", "-L", path); err != nil {
			return p.fail("restricted key", fmt.Errorf("%s is a symbolic link; refusing to write through it as administrator", path))
		}
	}
	// Write a new file next to the final one and move it into place, so a
	// reader never sees half a key and nothing is written through a link.
	staged := keyFile + ".strata-new"
	if _, err := p.remote(ctx, p.res.AuthLine+"\n", "install", "-m", "0600", "-o", acct, "/dev/stdin", staged); err != nil {
		return p.fail("restricted key", err)
	}
	if _, err := p.remote(ctx, "", "mv", "-T", "--", staged, keyFile); err != nil {
		_, _ = p.remote(context.WithoutCancel(ctx), "", "rm", "-f", "--", staged) // do not leave the staged key behind
		return p.fail("restricted key", err)
	}
	mode := "history can be purged"
	if s.AppendOnly {
		mode = "append-only"
	}
	p.step("restricted key", "ok", "runs only the repository service inside "+p.res.RepoPath+"; no shell, forwarding or agent; "+mode)

	// Storage snapshot timer.
	script := "/usr/local/sbin/" + s.timer()
	units := "/etc/systemd/system/" + s.timer()
	svc, tm := timerUnits(s, script)
	for _, w := range []struct{ path, body, mode string }{{script, SnapshotScript(ds, s.StorageRetention), "0755"}, {units + ".service", svc, "0644"}, {units + ".timer", tm, "0644"}} {
		if _, err := p.remote(ctx, w.body, "tee", w.path); err != nil {
			return p.fail("snapshot timer", err)
		}
		if _, err := p.remote(ctx, "", "chmod", w.mode, w.path); err != nil {
			return p.fail("snapshot timer", err)
		}
	}
	for _, c := range [][]string{{"systemctl", "daemon-reload"}, {"systemctl", "enable", "--now", s.timer() + ".timer"}} {
		if _, err := p.remote(ctx, "", c...); err != nil {
			return p.fail("snapshot timer", err)
		}
	}
	p.step("snapshot timer", "ok", fmt.Sprintf("%s.timer, keeps strata-auto snapshots for %s", s.timer(), s.StorageRetention))

	return p.verify(ctx, home, keyFile)
}

// strataAccount reports whether a passwd line belongs to an account strata
// created (marker in the comment field) and is not uid 0.
func strataAccount(line string) bool {
	f := strings.Split(strings.TrimSpace(line), ":")
	return len(f) >= 6 && f[2] != "0" && f[4] == "strata-backup-account"
}

func passwdHome(line string) string {
	f := strings.Split(line, ":")
	if len(f) < 6 {
		return ""
	}
	return f[5]
}

// verify reports the outcome of each check; any failure fails the whole run.
func (p *provisioner) verify(ctx context.Context, home, keyFile string) (ProvisionResult, error) {
	s, acct := p.s, p.s.account()
	var bad []string
	check := func(name string, ok bool, detail string) {
		if ok {
			p.step("verify "+name, "ok", detail)
			return
		}
		p.step("verify "+name, "failed", detail)
		bad = append(bad, name)
	}
	out, err := p.remote(ctx, "", "zfs", "list", "-H", "-o", "name", p.res.Dataset)
	check("dataset", err == nil && out == p.res.Dataset, p.res.Dataset)
	out, err = p.remote(ctx, "", "stat", "-c", "%U", p.res.RepoPath)
	check("repository owner", err == nil && out == acct, "owned by "+acct)
	out, err = p.remote(ctx, "", "cat", keyFile)
	check("key restrictions", err == nil && out == p.res.AuthLine && strings.Contains(out, ",restrict "), "the installed entry matches the restricted form")
	out, err = p.remote(ctx, "", "systemctl", "is-active", s.timer()+".timer")
	check("timer active", err == nil && out == "active", s.timer()+".timer")
	listSnaps := func() (map[string]bool, error) {
		o, err := p.remote(ctx, "", "zfs", "list", "-H", "-t", "snapshot", "-o", "name", "-d", "1", p.res.Dataset)
		known := map[string]bool{}
		for _, l := range strings.Split(o, "\n") {
			known[strings.TrimSpace(l)] = true
		}
		return known, err
	}
	before, berr := listSnaps()
	if berr != nil {
		before = map[string]bool{} // no snapshot exists yet
	}
	if _, err = p.remote(ctx, "", "systemctl", "start", s.timer()+".service"); err == nil {
		after, aerr := listSnaps()
		fresh := false
		for n := range after {
			fresh = fresh || (strings.Contains(n, "@strata-auto-") && !before[n])
		}
		check("snapshot job", aerr == nil && fresh, "running the timer's job takes a new storage snapshot")
	} else {
		check("snapshot job", false, Excerpt(err.Error()))
	}
	if s.Probe != nil {
		got, perr := s.Probe(ctx, acct)
		// A shell would answer; the repository service refuses or stays silent. An
		// ssh failure (status 255: refused key, unreachable host) proves nothing.
		switch {
		case perr != nil && (strings.Contains(perr.Error(), "status 255") || strings.Contains(strings.ToLower(perr.Error()), "permission denied")):
			check("no shell", false, "the key could not log in at all, so nothing was proven about its restrictions: "+Excerpt(perr.Error()))
		default:
			check("no shell", !strings.Contains(got, ProbeMarker), "the key logs in but cannot open a shell"+probeNote(perr))
		}
	}
	if len(bad) > 0 {
		return p.res, fmt.Errorf("verification failed: %s", strings.Join(bad, ", "))
	}
	return p.res, nil
}

// ProbeMarker is what a command run through an unrestricted shell would print.
const ProbeMarker = "strata-shell-probe"

func probeNote(err error) string {
	if err != nil {
		return " (the server refused the command, as it should)"
	}
	return ""
}
