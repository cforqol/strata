// SPDX-License-Identifier: AGPL-3.0-or-later

// Package adapter invokes Borg, parses its output and normalizes its errors.
// It knows nothing about jobs, schedules or the user interface (plan 3.1).
//
// Borg is always run via execve with an explicit argv: no shell is involved,
// positional arguments follow "--", and archive paths are passed as
// "pp:" path-prefix patterns so special characters in file names are never
// interpreted. See docs/adr/0004 and docs/adr/0005.
package adapter

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Config configures a Client.
type Config struct {
	Bin        string        // borg binary; "borg" resolved via PATH when empty
	Repo       string        // repository location (path or ssh URL), required
	Passphrase Passphrase    // see Passphrase
	OpTimeout  time.Duration // bound for buffered operations; default 10m
	LockWait   int           // seconds borg waits for a repository lock; default 1
	Retries    int           // extra attempts for transient (unreachable) failures of idempotent reads; default 2
	Env        []string      // extra environment entries (e.g. BORG_BASE_DIR in tests)
	Logger     *slog.Logger  // default: discard
	Exec       Executor      // default: OSExecutor
	Sleep      func(context.Context, time.Duration) error
	Hostname   func() (string, error) // default os.Hostname; for lock-owner checks
	PIDAlive   func(int) bool         // default signal 0; for lock-owner checks
}

// Client runs borg against one repository.
type Client struct {
	cfg Config
	log *slog.Logger

	passMu sync.Mutex
	pass   []byte // passphrase from a command, kept in memory only so a password manager is asked once
}

// passphrase returns the secret; a command's output is cached for the life of
// the client, a file is re-read every time (it is cheap and may be rotated).
func (c *Client) passphrase(ctx context.Context) ([]byte, error) {
	if len(c.cfg.Passphrase.Command) == 0 {
		return c.cfg.Passphrase.read(ctx)
	}
	c.passMu.Lock()
	defer c.passMu.Unlock()
	if c.pass != nil {
		return c.pass, nil
	}
	secret, err := c.cfg.Passphrase.read(ctx)
	if err == nil {
		c.pass = secret
	}
	return secret, err
}

func (c *Client) hostname() (string, error) { return c.cfg.Hostname() }
func (c *Client) alive(pid int) bool        { return c.cfg.PIDAlive(pid) }

// NewClient validates cfg and applies defaults.
func NewClient(cfg Config) (*Client, error) {
	if cfg.Repo == "" || strings.ContainsRune(cfg.Repo, 0) {
		return nil, errors.New("adapter: repository location is required")
	}
	if isLocalRepo(cfg.Repo) && !filepath.IsAbs(cfg.Repo) {
		// Restores run borg in another working directory.
		abs, err := filepath.Abs(cfg.Repo)
		if err != nil {
			return nil, err
		}
		cfg.Repo = abs
	}
	if cfg.Bin == "" {
		cfg.Bin = "borg"
	}
	if cfg.OpTimeout <= 0 {
		cfg.OpTimeout = 10 * time.Minute
	}
	if cfg.LockWait <= 0 {
		cfg.LockWait = 1
	}
	if cfg.Retries < 0 {
		cfg.Retries = 0
	} else if cfg.Retries == 0 {
		cfg.Retries = 2
	}
	if cfg.Exec == nil {
		cfg.Exec = OSExecutor{}
	}
	if cfg.Hostname == nil {
		cfg.Hostname = fqdnHostname
	}
	if cfg.PIDAlive == nil {
		cfg.PIDAlive = pidAlive
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleepCtx
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return &Client{cfg: cfg, log: log.With("component", "adapter")}, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// spec describes one borg invocation.
type spec struct {
	op     string   // for errors and logs
	sub    string   // borg subcommand; "" for global flags only (--version)
	flags  []string // options for the subcommand
	pos    []string // positional arguments, placed after "--"
	noRepo bool     // true when the command needs no repository or passphrase
	dir    string   // working directory of the process
}

func (c *Client) argv(s spec) []string {
	a := []string{c.cfg.Bin}
	if s.sub == "" {
		return append(a, s.flags...)
	}
	a = append(a, "--log-json")
	a = append(a, strings.Fields(s.sub)...) // "key export" is a sub-subcommand
	a = append(a, "--lock-wait", strconv.Itoa(c.cfg.LockWait))
	a = append(a, s.flags...)
	a = append(a, "--")
	return append(a, s.pos...)
}

// safetyEnv are borg's switches that disable its downgrade protections.
var safetyEnv = map[string]bool{
	"BORG_RELOCATED_REPO_ACCESS_IS_OK": true, "BORG_UNKNOWN_UNENCRYPTED_REPO_ACCESS_IS_OK": true,
}

// secretEnv lists variables that could carry a passphrase in plain text; they
// are never inherited (plan 12).
var secretEnv = map[string]bool{
	"BORG_PASSPHRASE": true, "BORG_NEW_PASSPHRASE": true, "BORG_PASSCOMMAND": true,
	"BORG_PASSPHRASE_FD": true, "BORG_NEW_PASSCOMMAND": true, "TZ": true,
}

func (c *Client) environ() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !secretEnv[name] && !safetyEnv[name] {
			env = append(env, kv)
		}
	}
	// TZ=UTC makes borg's naive timestamps UTC (ADR 0004).
	env = append(env, "TZ=UTC")
	// Borg's relocation and unencrypted-repository prompts stay on whatever the
	// environment says; only the configuration may switch them off.
	env = append(env, "BORG_RELOCATED_REPO_ACCESS_IS_OK=no", "BORG_UNKNOWN_UNENCRYPTED_REPO_ACCESS_IS_OK=no")
	return append(env, c.cfg.Env...)
}

// job is a started borg process.
type job struct {
	c       *Client
	s       spec
	proc    Process
	cancel  context.CancelFunc // cancels the process
	opCtx   context.Context    // carries the operation deadline and caller cancellation
	redact  func(string) string
	started time.Time
	stop    func() // releases the operation timeout
}

// begin starts borg. The caller must read Stdout to EOF (or abandon it) and
// then call finish exactly once.
func (c *Client) begin(ctx context.Context, s spec, timeout time.Duration) (*job, error) {
	opCtx, stopTimeout := ctx, func() {}
	if timeout > 0 {
		opCtx, stopTimeout = context.WithTimeout(ctx, timeout)
	}
	fail := func(e *Error) (*job, error) { stopTimeout(); return nil, e }

	redact := redactor(nil)
	env := c.environ()
	var extra []*os.File
	if !s.noRepo && !c.cfg.Passphrase.empty() {
		secret, err := c.passphrase(opCtx)
		if err != nil {
			return fail(&Error{Kind: KindAuth, Op: s.op, ExitCode: -1, Msg: sanitize(err.Error()), Err: err})
		}
		r, err := pipeFor(secret)
		if err != nil {
			return fail(&Error{Kind: KindUnknown, Op: s.op, ExitCode: -1, Msg: "cannot pass passphrase to borg", Err: err})
		}
		defer func() { _ = r.Close() }() // borg has its own inherited copy once started
		extra = []*os.File{r}
		env = append(env, "BORG_PASSPHRASE_FD=3")
		redact = redactor(secret)
	}
	pctx, cancel := context.WithCancel(opCtx)
	argv := c.argv(s)
	c.log.Debug("borg start", "op", s.op, "argv", argv)
	proc, err := c.cfg.Exec.Start(pctx, Cmd{Argv: argv, Env: env, ExtraFiles: extra, Dir: s.dir})
	if err != nil {
		cancel()
		if cerr := opCtx.Err(); cerr != nil {
			// The deadline or the caller's cancel fired before the process started.
			kind := KindCanceled
			if errors.Is(cerr, context.DeadlineExceeded) {
				kind = KindTimeout
			}
			return fail(&Error{Kind: kind, Op: s.op, ExitCode: -1, Err: cerr})
		}
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, os.ErrNotExist) {
			return fail(&Error{Kind: KindNotInstalled, Op: s.op, ExitCode: -1, Msg: "borg binary not found: install borgbackup", Err: err})
		}
		return fail(&Error{Kind: KindUnknown, Op: s.op, ExitCode: -1, Msg: sanitize(err.Error()), Err: err})
	}
	return &job{c: c, s: s, proc: proc, cancel: cancel, opCtx: opCtx, redact: redact, started: time.Now(), stop: stopTimeout}, nil
}

func (j *job) stdout() io.Reader { return j.proc.Stdout() }

// finish reaps the process and returns the typed result. consumeErr is any
// error the caller hit while reading stdout; it makes borg terminate early.
func (j *job) finish(consumeErr error) (int, error) {
	defer j.stop()
	defer j.cancel()
	// A protocol error on truncated output is usually the symptom of borg
	// failing; let a finished process speak for itself before stopping it.
	finished := false
	if consumeErr != nil {
		if errors.Is(consumeErr, KindProtocol) {
			n, err := io.CopyN(io.Discard, j.stdout(), maxDrain)
			finished = errors.Is(err, io.EOF) && n < maxDrain
		}
		j.cancel() // stop borg early; it releases its lock on SIGTERM
	}
	exit, stderr, werr := j.proc.Wait()
	dur := time.Since(j.started)
	if cerr := j.opCtx.Err(); cerr != nil {
		kind := KindCanceled
		if errors.Is(cerr, context.DeadlineExceeded) {
			kind = KindTimeout
		}
		j.c.log.Warn("borg aborted", "op", j.s.op, "kind", kind, "duration", dur)
		return exit, &Error{Kind: kind, Op: j.s.op, ExitCode: exit, Err: cerr}
	}
	if consumeErr != nil && (!finished || exit < 2) {
		return exit, consumeErr
	}
	switch {
	case werr != nil:
		return exit, &Error{Kind: KindUnknown, Op: j.s.op, ExitCode: -1, Msg: sanitize(werr.Error()), Err: werr}
	case exit == 0:
		j.c.log.Debug("borg done", "op", j.s.op, "duration", dur)
		return exit, nil
	case exit == 1:
		// Borg's "warning" status: the command completed.
		j.c.log.Warn("borg completed with warnings", "op", j.s.op, "duration", dur,
			"stderr", classify(j.s.op, exit, stderr, j.redact).Msg)
		return exit, nil
	}
	e := classify(j.s.op, exit, stderr, j.redact)
	j.c.log.Warn("borg failed", "op", j.s.op, "kind", e.Kind, "exit", exit, "msgid", e.MsgID,
		"duration", dur, "stderr", e.Msg)
	return exit, e
}

// run starts borg, hands stdout to consume and returns the typed result.
func (c *Client) run(ctx context.Context, s spec, consume func(io.Reader) error) error {
	j, err := c.begin(ctx, s, c.cfg.OpTimeout)
	if err != nil {
		return err
	}
	cerr := consume(j.stdout())
	_, err = j.finish(cerr)
	return err
}

// runRetry is run for idempotent buffered reads: transient unreachable
// failures are retried with exponential backoff, bounded by cfg.Retries.
func (c *Client) runRetry(ctx context.Context, s spec, consume func(io.Reader) error) error {
	var err error
	for attempt := 0; ; attempt++ {
		err = c.run(ctx, s, consume)
		if err == nil || !errors.Is(err, KindUnreachable) || attempt >= c.cfg.Retries {
			return err
		}
		delay := time.Second << attempt
		c.log.Info("borg unreachable; retrying", "op", s.op, "attempt", attempt+1, "delay", delay)
		if serr := c.cfg.Sleep(ctx, delay); serr != nil {
			return err
		}
	}
}

var versionRe = regexp.MustCompile(`^borg\s+(\d+)\.(\d+)\.(\d+)`)

// MinMajor/MinMinor define the oldest supported borg (ADR 0004); borg 2.x has
// a different CLI and is not supported.
const (
	supportedMajor = 1
	minMinor       = 2
)

// Version returns borg's version string (e.g. "1.2.0") and fails with
// KindUnsupported when it is outside the supported range.
func (c *Client) Version(ctx context.Context) (string, error) {
	var out []byte
	err := c.run(ctx, spec{op: "version", flags: []string{"--version"}, noRepo: true}, func(r io.Reader) error {
		var rerr error
		out, rerr = io.ReadAll(io.LimitReader(r, 1024))
		return rerr
	})
	if err != nil {
		return "", err
	}
	return checkVersion(strings.TrimSpace(string(out)))
}

func checkVersion(s string) (string, error) {
	m := versionRe.FindStringSubmatch(s)
	if m == nil {
		return "", protocolError("version", "unrecognized borg version output %q", sanitize(s))
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	v := m[1] + "." + m[2] + "." + m[3]
	if major != supportedMajor || minor < minMinor {
		return v, &Error{Kind: KindUnsupported, Op: "version", ExitCode: 0,
			Msg: fmt.Sprintf("borg %s is not supported; need %d.%d or newer 1.x", v, supportedMajor, minMinor)}
	}
	return v, nil
}

// ListArchives returns the repository identity and all archives, oldest first
// as borg reports them.
func (c *Client) ListArchives(ctx context.Context) (Listing, error) {
	var l Listing
	s := spec{op: "list", sub: "list", flags: []string{"--json"}, pos: []string{c.cfg.Repo}}
	err := c.runRetry(ctx, s, func(r io.Reader) error {
		b, err := io.ReadAll(io.LimitReader(r, 256<<20))
		if err != nil {
			return err
		}
		l, err = decodeListing(b)
		if err != nil {
			return protocolError("list", "%v", err)
		}
		return nil
	})
	return l, err
}

// maxDrain bounds how much output is discarded to reach a finished borg's exit status.
const maxDrain = 1 << 20

// maxRecord bounds a single json-lines record (PATH_MAX-sized paths escape to a few KiB).
const maxRecord = 1 << 20

// WalkEntries streams the entries of archive at or below prefix (a path
// prefix on directory boundaries; "" is everything) to fn, in borg's order.
// fn returning an error stops the walk and that error is returned unchanged.
func (c *Client) WalkEntries(ctx context.Context, archive, prefix string, fn func(Entry) error) error {
	if archive == "" || strings.ContainsRune(archive, 0) || strings.ContainsRune(prefix, 0) {
		return errors.New("adapter: invalid archive or path")
	}
	pos := []string{c.cfg.Repo + "::" + archive}
	if prefix = cleanPath(prefix); prefix != "" {
		pos = append(pos, "pp:"+prefix)
	}
	s := spec{op: "list-entries", sub: "list", flags: []string{"--json-lines"}, pos: pos}
	return c.run(ctx, s, func(r io.Reader) error {
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 0, 64<<10), maxRecord)
		for sc.Scan() {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) == 0 {
				continue
			}
			e, err := decodeEntry(line)
			if err != nil {
				return protocolError("list-entries", "%v", err)
			}
			if err := fn(e); err != nil {
				return err
			}
		}
		if err := sc.Err(); err != nil {
			if errors.Is(err, bufio.ErrTooLong) {
				return protocolError("list-entries", "record larger than %d bytes", maxRecord)
			}
			return err
		}
		return nil
	})
}
