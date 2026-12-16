// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeProc is a canned process.
type fakeProc struct {
	out    io.Reader
	exit   int
	stderr string
	wait   func() // optional: blocks until the test releases it
}

func (p *fakeProc) Stdout() io.Reader { return p.out }
func (p *fakeProc) Wait() (int, []byte, error) {
	if p.wait != nil {
		p.wait()
	}
	return p.exit, []byte(p.stderr), nil
}

// fakeExec records invocations and replays canned processes.
type fakeExec struct {
	calls []Cmd
	next  func(n int, ctx context.Context, c Cmd) (Process, error)
}

func (f *fakeExec) Start(ctx context.Context, c Cmd) (Process, error) {
	f.calls = append(f.calls, c)
	return f.next(len(f.calls)-1, ctx, c)
}

func canned(out string, exit int, stderr string) func(int, context.Context, Cmd) (Process, error) {
	return func(int, context.Context, Cmd) (Process, error) {
		return &fakeProc{out: strings.NewReader(out), exit: exit, stderr: stderr}, nil
	}
}

func newTestClient(t *testing.T, fe *fakeExec, mod func(*Config)) *Client {
	t.Helper()
	cfg := Config{Repo: "/repo", Exec: fe, Sleep: func(context.Context, time.Duration) error { return nil }}
	if mod != nil {
		mod(&cfg)
	}
	c, err := NewClient(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const listingJSON = `{"archives":[{"name":"a1","id":"ab","time":"2024-11-20T12:00:00.000000"}],
"encryption":{"mode":"none"},"repository":{"id":"rid","location":"/repo"}}`

func TestNewClientValidation(t *testing.T) {
	for _, repo := range []string{"", "a\x00b"} {
		if _, err := NewClient(Config{Repo: repo}); err == nil {
			t.Errorf("repo %q accepted", repo)
		}
	}
	c, err := NewClient(Config{Repo: "r", Retries: -1})
	if err != nil || c.cfg.Retries != 0 || c.cfg.Bin != "borg" || c.cfg.LockWait != 1 {
		t.Fatalf("defaults wrong: %+v %v", c.cfg, err)
	}
}

func TestArgvIsSafeForHostileNames(t *testing.T) {
	fe := &fakeExec{next: canned("", 0, "")}
	c := newTestClient(t, fe, nil)
	hostile := "docs/it's \"q\" $HOME `id`\nnew; rm -rf ~ *"
	if err := c.WalkEntries(context.Background(), "snap `x`", hostile, func(Entry) error { return nil }); err != nil {
		t.Fatal(err)
	}
	argv := fe.calls[0].Argv
	want := []string{"borg", "--log-json", "list", "--lock-wait", "1", "--json-lines", "--", "/repo::snap `x`", "pp:" + hostile}
	if strings.Join(argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv = %q, want %q", argv, want)
	}
	for _, a := range argv[:7] {
		if strings.ContainsAny(a, "$`\n") {
			t.Fatalf("hostile text leaked before --: %q", a)
		}
	}
}

func TestEnvironmentNeverInheritsPlainPassphrase(t *testing.T) {
	t.Setenv("BORG_PASSPHRASE", "leak-me")
	t.Setenv("BORG_PASSCOMMAND", "echo leak")
	t.Setenv("TZ", "America/New_York")
	fe := &fakeExec{next: canned(listingJSON, 0, "")}
	c := newTestClient(t, fe, func(c *Config) { c.Env = []string{"BORG_BASE_DIR=/x"} })
	if _, err := c.ListArchives(context.Background()); err != nil {
		t.Fatal(err)
	}
	env := strings.Join(fe.calls[0].Env, "\n")
	for _, bad := range []string{"leak-me", "BORG_PASSCOMMAND", "America/New_York"} {
		if strings.Contains(env, bad) {
			t.Errorf("environment contains %q", bad)
		}
	}
	if !strings.Contains(env, "TZ=UTC") || !strings.Contains(env, "BORG_BASE_DIR=/x") {
		t.Errorf("TZ=UTC or extra env missing")
	}
}

func TestPassphraseFileIsPassedViaFDNotEnvOrArgv(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(pw, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var got string
	fe := &fakeExec{next: func(_ int, _ context.Context, c Cmd) (Process, error) {
		b, _ := io.ReadAll(c.ExtraFiles[0])
		got = string(b)
		return &fakeProc{out: strings.NewReader(listingJSON)}, nil
	}}
	c := newTestClient(t, fe, func(c *Config) { c.Passphrase = Passphrase{File: pw} })
	if _, err := c.ListArchives(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got != "s3cret\n" {
		t.Fatalf("fd content = %q", got)
	}
	call := fe.calls[0]
	all := strings.Join(append(append([]string{}, call.Argv...), call.Env...), "\n")
	if strings.Contains(all, "s3cret") || !strings.Contains(all, "BORG_PASSPHRASE_FD=3") {
		t.Fatalf("secret leaked or fd not announced")
	}
}

func TestPassphraseSources(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good")
	loose := filepath.Join(dir, "loose")
	empty := filepath.Join(dir, "empty")
	big := filepath.Join(dir, "big")
	for p, c := range map[string]string{good: "pw\r\n", loose: "pw", empty: "\n", big: strings.Repeat("x", 5000)} {
		mode := os.FileMode(0o600)
		if p == loose {
			mode = 0o644
		}
		if err := os.WriteFile(p, []byte(c), mode); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if b, err := (Passphrase{File: good}).read(ctx); err != nil || string(b) != "pw" {
		t.Fatalf("good file: %q %v", b, err)
	}
	for name, p := range map[string]Passphrase{
		"loose perms": {File: loose},
		"empty":       {File: empty},
		"too big":     {File: big},
		"missing":     {File: filepath.Join(dir, "nope")},
		"directory":   {File: dir},
		"both":        {File: good, Command: []string{"echo", "x"}},
		"cmd fails":   {Command: []string{"false"}},
		"cmd missing": {Command: []string{"strata-no-such-binary"}},
		"cmd empty":   {Command: []string{"true"}},
	} {
		if _, err := p.read(ctx); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if b, err := (Passphrase{Command: []string{"printf", "from-cmd\n"}}).read(ctx); err != nil || string(b) != "from-cmd" {
		t.Fatalf("command: %q %v", b, err)
	}
	if b, err := (Passphrase{}).read(ctx); b != nil || err != nil {
		t.Fatalf("empty source: %q %v", b, err)
	}
}

func TestBadPassphraseSourceIsAuthError(t *testing.T) {
	fe := &fakeExec{next: canned("", 0, "")}
	c := newTestClient(t, fe, func(c *Config) { c.Passphrase = Passphrase{File: filepath.Join(t.TempDir(), "missing")} })
	_, err := c.ListArchives(context.Background())
	if !errors.Is(err, KindAuth) || len(fe.calls) != 0 {
		t.Fatalf("err=%v calls=%d", err, len(fe.calls))
	}
}

func TestClassify(t *testing.T) {
	jl := func(level, id, msg string) string {
		s := `{"type":"log_message","levelname":"` + level + `","message":"` + msg + `"`
		if id != "" {
			s += `,"msgid":"` + id + `"`
		}
		return s + "}\n"
	}
	cases := []struct {
		name   string
		stderr string
		want   Kind
	}{
		{"wrong passphrase", jl("ERROR", "PassphraseWrong", "passphrase is incorrect"), KindAuth},
		{"no passphrase", jl("ERROR", "NoPassphraseFailure", "cannot"), KindAuth},
		{"lock timeout", jl("ERROR", "LockTimeout", "lock"), KindLock},
		{"repo missing", jl("ERROR", "Repository.DoesNotExist", "gone"), KindNotFound},
		{"archive missing", jl("CRITICAL", "Archive.DoesNotExist", "gone"), KindNotFound},
		{"archive exists", jl("ERROR", "Archive.AlreadyExists", "dup"), KindExists},
		{"integrity", jl("ERROR", "IntegrityError", "bad"), KindCorruption},
		{"capacity", jl("ERROR", "Repository.InsufficientFreeSpaceError", "full"), KindCapacity},
		{"conn closed", jl("ERROR", "ConnectionClosedWithHint", "closed"), KindUnreachable},
		{"ssh refused", "ssh: connect to host h port 22: Connection refused\n", KindUnreachable},
		{"ssh dns", "ssh: Could not resolve hostname h\n", KindUnreachable},
		{"ssh key", "u@h: Permission denied (publickey).\n", KindAuth},
		{"warning only then error text", jl("WARNING", "", "meh") + "No space left on device\n", KindCapacity},
		{"prompt then json on one line", "Enter passphrase for key /r: " + strings.Replace(jl("ERROR", "NoPassphraseFailure", "cannot"), `{"type":`, `{"type": `, 1), KindAuth},
		{"unknown", jl("ERROR", "SomethingNew", "huh"), KindUnknown},
		{"garbage", "\x1b[31mboom\x1b[0m\n", KindUnknown},
	}
	for _, tc := range cases {
		e := classify("op", 2, []byte(tc.stderr), func(s string) string { return s })
		if e.Kind != tc.want || e.ExitCode != 2 || e.Op != "op" {
			t.Errorf("%s: kind=%s want %s", tc.name, e.Kind, tc.want)
		}
		if strings.ContainsAny(e.Msg, "\x1b\n") {
			t.Errorf("%s: unsanitized message %q", tc.name, e.Msg)
		}
	}
}

func TestClassifyBoundsAndRedacts(t *testing.T) {
	long := strings.Repeat("é", 2000) + " hunter2"
	e := classify("op", 2, []byte(long), redactor([]byte("hunter2")))
	if len(e.Msg) > maxExcerpt+3 || strings.Contains(e.Msg, "hunter2") {
		t.Fatalf("excerpt not bounded: len=%d", len(e.Msg))
	}
	e = classify("op", 2, []byte("my hunter2 leaked"), redactor([]byte("hunter2")))
	if strings.Contains(e.Msg, "hunter2") || !strings.Contains(e.Msg, "[redacted]") {
		t.Fatalf("not redacted: %q", e.Msg)
	}
}

func TestErrorTypeBehaviour(t *testing.T) {
	e := &Error{Kind: KindLock, Op: "list", Msg: "busy", Err: io.EOF}
	var err error = e
	if !errors.Is(err, KindLock) || errors.Is(err, KindAuth) || !errors.Is(err, io.EOF) {
		t.Fatal("Is/Unwrap broken")
	}
	if got := e.Error(); got != "borg list: lock: busy" {
		t.Fatalf("Error() = %q", got)
	}
	if (&Error{Kind: KindAuth, Op: "x"}).Error() != "borg x: auth" {
		t.Fatal("Error() without message")
	}
	if KindOf(nil) != "" || KindOf(errors.New("x")) != KindUnknown || KindOf(e) != KindLock {
		t.Fatal("KindOf broken")
	}
	if KindLock.Error() != "lock" {
		t.Fatal("Kind.Error")
	}
}

func TestDecodeEntryValidation(t *testing.T) {
	ok := `{"type":"-","mode":"-rw-r--r--","user":"u","group":"g","path":"./a b.txt","healthy":true,"source":"","linktarget":"","size":5,"mtime":"2024-11-20T12:00:00.000000"}`
	e, err := decodeEntry([]byte(ok))
	if err != nil || e.Path != "a b.txt" || e.Type != NodeFile || e.Size != 5 || e.MTime.Location() != time.UTC || !e.Healthy {
		t.Fatalf("ok record: %+v %v", e, err)
	}
	if e, _ := decodeEntry([]byte(`{"type":"d","path":".","mtime":"2024-11-20T12:00:00"}`)); e.Path != "" || e.Type != NodeDir {
		t.Fatalf("root: %+v", e)
	}
	if e, _ := decodeEntry([]byte(`{"type":"l","path":"/abs/l","linktarget":"t","mtime":"2024-11-20T12:00:00"}`)); e.Type != NodeSymlink || e.LinkTarget != "t" || e.Path != "abs/l" {
		t.Fatalf("symlink: %+v", e)
	}
	if e, err := decodeEntry([]byte(`{"type":"h","path":"h","source":"./orig","size":0,"mtime":"2024-11-20T12:00:00","healthy":false}`)); err != nil || e.Type != NodeFile || e.HardlinkOf != "orig" || e.Healthy {
		t.Fatalf("hardlink: %+v %v", e, err)
	}
	if e, _ := decodeEntry([]byte(`{"type":"-","path":"b","source":"a","size":0,"mtime":"2024-11-20T12:00:00"}`)); e.Type != NodeFile || e.HardlinkOf != "a" {
		t.Fatalf("regular further link: %+v", e)
	}
	if e, _ := decodeEntry([]byte(`{"type":"p","path":"fifo","mtime":"2024-11-20T12:00:00"}`)); e.Type != NodeOther {
		t.Fatalf("fifo: %+v", e)
	}
	bad := map[string]string{
		"not json":      `{`,
		"no type":       `{"path":"a","mtime":"2024-11-20T12:00:00"}`,
		"long type":     `{"type":"xx","path":"a","mtime":"2024-11-20T12:00:00"}`,
		"no path":       `{"type":"d","mtime":"2024-11-20T12:00:00"}`,
		"nul path":      `{"type":"d","path":"a\u0000b","mtime":"2024-11-20T12:00:00"}`,
		"no mtime":      `{"type":"d","path":"a"}`,
		"bad mtime":     `{"type":"d","path":"a","mtime":"yesterday"}`,
		"file no size":  `{"type":"-","path":"a","mtime":"2024-11-20T12:00:00"}`,
		"file neg size": `{"type":"-","path":"a","size":-1,"mtime":"2024-11-20T12:00:00"}`,
		"mistyped size": `{"type":"-","path":"a","size":"big","mtime":"2024-11-20T12:00:00"}`,
	}
	for name, line := range bad {
		if _, err := decodeEntry([]byte(line)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestDecodeListingValidation(t *testing.T) {
	l, err := decodeListing([]byte(listingJSON))
	if err != nil || l.Repo.ID != "rid" || len(l.Archives) != 1 || l.Archives[0].Name != "a1" ||
		!l.Archives[0].Time.Equal(time.Date(2024, 11, 20, 12, 0, 0, 0, time.UTC)) {
		t.Fatalf("%+v %v", l, err)
	}
	for name, doc := range map[string]string{
		"not json":         `[`,
		"no repo":          `{"archives":[]}`,
		"empty repo id":    `{"archives":[],"repository":{"id":""}}`,
		"archive no id":    `{"archives":[{"name":"a","time":"2024-11-20T12:00:00"}],"repository":{"id":"r"}}`,
		"archive no time":  `{"archives":[{"name":"a","id":"x"}],"repository":{"id":"r"}}`,
		"archive bad time": `{"archives":[{"name":"a","id":"x","time":"zz"}],"repository":{"id":"r"}}`,
	} {
		if _, err := decodeListing([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestListArchivesProtocolError(t *testing.T) {
	c := newTestClient(t, &fakeExec{next: canned(`{"archives":[]}`, 0, "")}, nil)
	if _, err := c.ListArchives(context.Background()); !errors.Is(err, KindProtocol) {
		t.Fatalf("err = %v", err)
	}
}

func TestWalkEntriesStreamsAndValidates(t *testing.T) {
	out := `{"type":"d","path":".","mtime":"2024-11-20T12:00:00"}` + "\n\n" +
		`{"type":"-","path":"a","size":1,"mtime":"2024-11-20T12:00:00"}` + "\n"
	c := newTestClient(t, &fakeExec{next: canned(out, 0, "")}, nil)
	var paths []string
	err := c.WalkEntries(context.Background(), "s", "", func(e Entry) error { paths = append(paths, e.Path); return nil })
	if err != nil || len(paths) != 2 {
		t.Fatalf("paths=%q err=%v", paths, err)
	}
	// Malformed record -> protocol error.
	c = newTestClient(t, &fakeExec{next: canned(`{"type":"-","path":"a"}`+"\n", 0, "")}, nil)
	if err := c.WalkEntries(context.Background(), "s", "", func(Entry) error { return nil }); !errors.Is(err, KindProtocol) {
		t.Fatalf("err = %v", err)
	}
	// Oversized record -> protocol error.
	huge := `{"type":"d","path":"` + strings.Repeat("a", maxRecord) + `","mtime":"2024-11-20T12:00:00"}` + "\n"
	c = newTestClient(t, &fakeExec{next: canned(huge, 0, "")}, nil)
	if err := c.WalkEntries(context.Background(), "s", "", func(Entry) error { return nil }); !errors.Is(err, KindProtocol) {
		t.Fatalf("oversized err = %v", err)
	}
	// Invalid arguments.
	for _, a := range [][2]string{{"", "p"}, {"a\x00", "p"}, {"a", "p\x00"}} {
		if err := c.WalkEntries(context.Background(), a[0], a[1], nil); err == nil {
			t.Errorf("accepted %q", a)
		}
	}
}

func TestWalkCallbackErrorStopsAndPassesThrough(t *testing.T) {
	line := `{"type":"d","path":"a","mtime":"2024-11-20T12:00:00"}` + "\n"
	c := newTestClient(t, &fakeExec{next: canned(line+line, 0, "")}, nil)
	stop := errors.New("enough")
	n := 0
	err := c.WalkEntries(context.Background(), "s", "", func(Entry) error { n++; return stop })
	if !errors.Is(err, stop) || n != 1 {
		t.Fatalf("err=%v n=%d", err, n)
	}
}

func TestExitCodes(t *testing.T) {
	// 1 = warning: success.
	c := newTestClient(t, &fakeExec{next: canned(listingJSON, 1, "warn")}, nil)
	if _, err := c.ListArchives(context.Background()); err != nil {
		t.Fatalf("warning exit must succeed: %v", err)
	}
	// 2 = error: classified.
	c = newTestClient(t, &fakeExec{next: canned("", 2, `{"type":"log_message","levelname":"ERROR","message":"x","msgid":"LockTimeout"}`)}, nil)
	if _, err := c.ListArchives(context.Background()); !errors.Is(err, KindLock) {
		t.Fatalf("err = %v", err)
	}
}

func TestStartFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want Kind
	}{
		"missing binary": {exec.ErrNotFound, KindNotInstalled},
		"enoent":         {os.ErrNotExist, KindNotInstalled},
		"other":          {errors.New("fork failed"), KindUnknown},
	} {
		fe := &fakeExec{next: func(int, context.Context, Cmd) (Process, error) { return nil, tc.err }}
		_, err := newTestClient(t, fe, nil).ListArchives(context.Background())
		if !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestRetriesAreBoundedAndOnlyForUnreachable(t *testing.T) {
	unreachable := `{"type":"log_message","levelname":"ERROR","message":"x","msgid":"ConnectionClosed"}`
	var slept []time.Duration
	mod := func(c *Config) {
		c.Sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	}
	fe := &fakeExec{next: canned("", 2, unreachable)}
	_, err := newTestClient(t, fe, mod).ListArchives(context.Background())
	if !errors.Is(err, KindUnreachable) || len(fe.calls) != 3 || len(slept) != 2 || slept[1] != 2*slept[0] {
		t.Fatalf("calls=%d slept=%v err=%v", len(fe.calls), slept, err)
	}
	// Recovers after a transient failure.
	fe = &fakeExec{next: func(n int, _ context.Context, _ Cmd) (Process, error) {
		if n == 0 {
			return &fakeProc{out: strings.NewReader(""), exit: 2, stderr: unreachable}, nil
		}
		return &fakeProc{out: strings.NewReader(listingJSON)}, nil
	}}
	if _, err := newTestClient(t, fe, mod).ListArchives(context.Background()); err != nil || len(fe.calls) != 2 {
		t.Fatalf("calls=%d err=%v", len(fe.calls), err)
	}
	// Auth errors are not retried.
	fe = &fakeExec{next: canned("", 2, `{"type":"log_message","levelname":"ERROR","message":"x","msgid":"PassphraseWrong"}`)}
	_, err = newTestClient(t, fe, mod).ListArchives(context.Background())
	if !errors.Is(err, KindAuth) || len(fe.calls) != 1 {
		t.Fatalf("auth retried: calls=%d", len(fe.calls))
	}
	// Retries disabled.
	fe = &fakeExec{next: canned("", 2, unreachable)}
	newTestClient(t, fe, func(c *Config) { c.Retries = -1 }).ListArchives(context.Background()) //nolint:errcheck
	if len(fe.calls) != 1 {
		t.Fatalf("retries not disabled: %d", len(fe.calls))
	}
	// Cancellation during backoff ends the loop.
	fe = &fakeExec{next: canned("", 2, unreachable)}
	_, err = newTestClient(t, fe, func(c *Config) {
		c.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
	}).ListArchives(context.Background())
	if !errors.Is(err, KindUnreachable) || len(fe.calls) != 1 {
		t.Fatalf("calls=%d err=%v", len(fe.calls), err)
	}
}

// blockingExec returns a process whose output blocks until the context ends.
func blockingExec() *fakeExec {
	return &fakeExec{next: func(_ int, ctx context.Context, _ Cmd) (Process, error) {
		pr, pw := io.Pipe()
		go func() { <-ctx.Done(); _ = pw.CloseWithError(ctx.Err()) }()
		return &fakeProc{out: pr, exit: -1, wait: func() { <-ctx.Done() }}, nil
	}}
}

func TestTimeoutAndCancellation(t *testing.T) {
	c := newTestClient(t, blockingExec(), func(c *Config) { c.OpTimeout = 30 * time.Millisecond })
	if _, err := c.ListArchives(context.Background()); !errors.Is(err, KindTimeout) {
		t.Fatalf("timeout err = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(20 * time.Millisecond); cancel() }()
	c = newTestClient(t, blockingExec(), nil)
	if _, err := c.ListArchives(ctx); !errors.Is(err, KindCanceled) {
		t.Fatalf("cancel err = %v", err)
	}
}

func TestVersion(t *testing.T) {
	for out, want := range map[string]struct {
		v    string
		kind Kind
	}{
		"borg 1.2.0\n":  {"1.2.0", ""},
		"borg 1.4.1\n":  {"1.4.1", ""},
		"borg 1.1.18\n": {"1.1.18", KindUnsupported},
		"borg 2.0.0\n":  {"2.0.0", KindUnsupported},
		"banana\n":      {"", KindProtocol},
	} {
		c := newTestClient(t, &fakeExec{next: canned(out, 0, "")}, nil)
		v, err := c.Version(context.Background())
		if v != want.v || (want.kind == "" && err != nil) || (want.kind != "" && !errors.Is(err, want.kind)) {
			t.Errorf("%q: v=%q err=%v", out, v, err)
		}
	}
	fe := &fakeExec{next: canned("", 2, "boom")}
	if _, err := newTestClient(t, fe, nil).Version(context.Background()); err == nil {
		t.Fatal("version failure ignored")
	}
	if strings.Join(fe.calls[0].Argv, " ") != "borg --version" || len(fe.calls[0].ExtraFiles) != 0 {
		t.Fatalf("argv = %v", fe.calls[0].Argv)
	}
}

func TestLoggingNeverContainsPassphrase(t *testing.T) {
	pw := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(pw, []byte("topsecret"), 0o600); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	fe := &fakeExec{next: canned("", 2, "bad topsecret thing")}
	c := newTestClient(t, fe, func(c *Config) {
		c.Passphrase = Passphrase{File: pw}
		c.Logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	_, _ = c.ListArchives(context.Background())
	if strings.Contains(buf.String(), "topsecret") || !strings.Contains(buf.String(), "borg failed") {
		t.Fatalf("log output: %s", buf.String())
	}
}

func TestBoundedBuffer(t *testing.T) {
	b := &boundedBuffer{max: 4}
	_, _ = b.Write([]byte("ab"))
	_, _ = b.Write([]byte("cdef"))
	_, _ = b.Write([]byte("gh"))
	if string(b.Bytes()) != "abcd" {
		t.Fatalf("got %q", b.Bytes())
	}
}

func TestSleepCtx(t *testing.T) {
	if err := sleepCtx(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepCtx(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

// A passphrase command runs once per client, not once per borg call.
func TestPassphraseCommandIsCached(t *testing.T) {
	counter := filepath.Join(t.TempDir(), "n")
	fe := &fakeExec{next: canned(listingJSON, 0, "")}
	c := newTestClient(t, fe, func(cfg *Config) {
		cfg.Passphrase = Passphrase{Command: []string{"sh", "-c", "echo x >> " + counter + "; echo secret"}}
	})
	for i := 0; i < 3; i++ {
		if _, err := c.ListArchives(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(counter); strings.Count(string(b), "x") != 1 {
		t.Fatalf("passphrase command ran %q times", b)
	}
}
