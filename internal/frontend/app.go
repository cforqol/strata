// SPDX-License-Identifier: AGPL-3.0-or-later

// Package frontend is the command-line layer (plan 3.1). It consumes the core
// (and, for the minimal backup in 0.1.0, the adapter through a small
// interface); nothing below it knows about the user interface.
package frontend

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/config"
	"github.com/cforqol/strata/internal/core"
)

// Exit codes (plan 18.1). ExitNotFound is an extension for browse commands:
// a lookup that finds nothing is not a repository fault (docs/adr/0007).
const (
	ExitOK          = 0
	ExitPartial     = 1
	ExitUnreachable = 2
	ExitRepo        = 3
	ExitConfig      = 4
	ExitNotFound    = 5
	ExitInterrupted = 130
)

// Settings locate the repository. Until the config loader exists (0.2.0)
// they come from flags and environment variables holding paths, never secrets.
type Settings struct {
	Repo              string
	PassphraseFile    string
	PassphraseCommand []string
}

// Backend is what the commands need: the core plus snapshot creation.
type Backend interface {
	core.FS
	Create(ctx context.Context, name string, paths []string, opts adapter.CreateOptions) (adapter.CreateResult, error)
	InitRepo(ctx context.Context, mode string) error
	ExportKey(ctx context.Context, dest string) error
}

// App wires the commands to their dependencies; every field is injectable.
type App struct {
	Out, Err        io.Writer
	Getenv          func(string) string
	Now             func() time.Time
	Loc             *time.Location // zone for date selectors; nil means time.Local
	Open            func(Settings, *slog.Logger) (Backend, error)
	LoadConfig      func(path string) (*config.Config, error) // default: config.Load with the process environment
	ConfigPath      func() string                             // default: the XDG location
	Version, Commit string
}

// New returns an App using the process environment and real borg.
func New(out, errw io.Writer, version, commit string) *App {
	return &App{Out: out, Err: errw, Getenv: os.Getenv, Now: time.Now, Open: openBorg,
		LoadConfig: func(p string) (*config.Config, error) { return config.Load(p, config.DefaultEnv()) },
		ConfigPath: func() string { return config.DefaultEnv().DefaultConfigPath() },
		Version:    version, Commit: commit}
}

type borgBackend struct {
	*core.Direct
	cl *adapter.Client
}

func (b borgBackend) Create(ctx context.Context, name string, paths []string, o adapter.CreateOptions) (adapter.CreateResult, error) {
	return b.cl.Create(ctx, name, paths, o)
}

func (b borgBackend) InitRepo(ctx context.Context, mode string) error {
	return b.cl.InitRepo(ctx, mode)
}
func (b borgBackend) ExportKey(ctx context.Context, dest string) error {
	return b.cl.ExportKey(ctx, dest)
}

func openBorg(s Settings, log *slog.Logger) (Backend, error) {
	cl, err := adapter.NewClient(adapter.Config{Repo: s.Repo, Passphrase: adapter.Passphrase{File: s.PassphraseFile, Command: s.PassphraseCommand}, Logger: log})
	if err != nil {
		return nil, err
	}
	return borgBackend{Direct: core.NewDirect(cl, log), cl: cl}, nil
}

const usage = `usage: strata [--repo PATH] [--passphrase-file FILE] [--verbose] <command>

  list                          list snapshots, newest first
  cat [-s SNAPSHOT] PATH        write a file's contents to standard output
  run [--name N] PATH...        back up PATHs into a new snapshot now
  init --repo-path PATH ...     one-time setup; writes the config once (see strata init -h)

The repository comes from --repo or STRATA_REPO; the passphrase file from
--passphrase-file or STRATA_PASSPHRASE_FILE.
`

// Run executes args (without the program name) and returns the exit code.
func (a *App) Run(ctx context.Context, args []string) int {
	fs := flag.NewFlagSet("strata", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	fs.Usage = func() {}
	repo := fs.String("repo", a.Getenv("STRATA_REPO"), "")
	pass := fs.String("passphrase-file", a.Getenv("STRATA_PASSPHRASE_FILE"), "")
	cfgFlag := fs.String("config", a.Getenv("STRATA_CONFIG"), "")
	verbose := fs.Bool("verbose", false, "")
	showVersion := fs.Bool("version", false, "")
	help := fs.Bool("help", false, "")
	fs.BoolVar(help, "h", false, "")
	if err := fs.Parse(args); err != nil {
		_, _ = fmt.Fprint(a.Err, usage)
		return ExitConfig
	}
	switch {
	case *showVersion:
		_, _ = fmt.Fprintln(a.Out, "strata", a.Version, a.Commit)
		return ExitOK
	case *help:
		_, _ = fmt.Fprint(a.Out, usage)
		return ExitOK
	}
	rest := fs.Args()
	cmd, cargs := "list", []string(nil)
	if len(rest) > 0 {
		cmd, cargs = rest[0], rest[1:]
	}
	if cmd == "help" {
		_, _ = fmt.Fprint(a.Out, usage)
		return ExitOK
	}
	level := slog.LevelWarn
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(a.Err, &slog.HandlerOptions{Level: level}))
	if cmd == "init" {
		return a.initCmd(ctx, a.configPath(*cfgFlag), cargs, log)
	}
	var run func(context.Context, Backend, []string) int
	switch cmd {
	case "list":
		run = a.list
	case "cat":
		run = a.cat
	case "run":
		run = a.backup
	default:
		a.fail(fmt.Errorf("unknown command %q", cmd))
		_, _ = fmt.Fprint(a.Err, usage)
		return ExitConfig
	}
	st, code, ok := a.settings(*repo, *pass, *cfgFlag, len(rest) == 0)
	if !ok {
		return code
	}
	b, err := a.Open(st, log)
	if err != nil {
		return a.failCode(err)
	}
	return run(ctx, b, cargs)
}

// settings resolves where the repository is: flags and environment win, then
// the configuration file. ok=false means code is the exit status to return
// (including the designed "not configured" screen, plan 7.6).
func (a *App) settings(repo, pass, cfgFlag string, home bool) (Settings, int, bool) {
	if repo != "" {
		return Settings{Repo: repo, PassphraseFile: pass}, 0, true
	}
	path, explicit := cfgFlag, cfgFlag != ""
	if !explicit {
		path = a.ConfigPath()
	}
	cfg, err := a.LoadConfig(path)
	switch {
	case err == nil:
		d := cfg.Destination
		return Settings{Repo: d.RepoURL(), PassphraseFile: d.PassphraseFile, PassphraseCommand: d.PassphraseCommand}, 0, true
	case errors.Is(err, os.ErrNotExist) && !explicit:
		if home {
			_, _ = fmt.Fprintln(a.Out, "strata: not configured. Run `strata init` to set up, or pass --repo PATH.")
			return Settings{}, ExitOK, false
		}
		a.fail(errors.New("no repository configured: run `strata init`, pass --repo or set STRATA_REPO"))
		return Settings{}, ExitConfig, false
	}
	a.fail(err)
	return Settings{}, ExitConfig, false
}

func (a *App) configPath(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	return a.ConfigPath()
}

func (a *App) fail(err error) { _, _ = fmt.Fprintln(a.Err, "strata:", err) }

// failCode prints err with a hint and maps it to an exit code.
func (a *App) failCode(err error) int {
	a.fail(err)
	code, hint := classify(err)
	if hint != "" {
		_, _ = fmt.Fprintln(a.Err, "hint:", hint)
	}
	return code
}

func classify(err error) (int, string) {
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, adapter.KindCanceled):
		return ExitInterrupted, ""
	case errors.Is(err, core.ErrPathNotFound), errors.Is(err, core.ErrNotDir), errors.Is(err, core.ErrNotFile),
		errors.Is(err, core.ErrInvalidPath), errors.Is(err, core.ErrNoSnapshot):
		return ExitNotFound, ""
	case errors.Is(err, config.ErrConfig):
		return ExitConfig, ""
	case errors.Is(err, core.ErrBadSelector):
		return ExitConfig, "selectors: @latest, @2024-11-20, @2024-11-20T15:04, @~3d (m h d w mo y) or a snapshot name"
	case errors.Is(err, adapter.KindUnreachable):
		return ExitUnreachable, "the destination could not be reached; check the network and that the server is awake"
	case errors.Is(err, adapter.KindNotInstalled), errors.Is(err, adapter.KindUnsupported):
		return ExitConfig, "strata needs borgbackup 1.2 or newer 1.x on PATH"
	case errors.Is(err, adapter.KindAuth):
		return ExitRepo, "check the passphrase file (and that its mode is 0600) and the SSH key"
	case errors.Is(err, adapter.KindLock):
		return ExitRepo, "another run may be active, or a crashed run left a lock"
	case errors.Is(err, adapter.KindCorruption):
		return ExitRepo, "the repository reports damage; do not write to it until it is checked"
	}
	return ExitRepo, ""
}

func (a *App) selectorEnv() core.Env {
	loc := a.Loc
	if loc == nil {
		loc = time.Local
	}
	return core.Env{Now: a.Now(), Loc: loc}
}

func (a *App) list(ctx context.Context, b Backend, args []string) int {
	if len(args) != 0 {
		a.fail(errors.New("list takes no arguments"))
		return ExitConfig
	}
	snaps, err := b.Snapshots(ctx)
	if err != nil {
		return a.failCode(err)
	}
	if len(snaps) == 0 {
		_, _ = fmt.Fprintln(a.Out, "No snapshots yet. Create one with: strata run PATH...")
		return ExitOK
	}
	now := a.Now()
	tw := tabwriter.NewWriter(a.Out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(tw, "SNAPSHOT\tTIME (UTC)\tAGE")
	for _, s := range snaps {
		_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", sanitizeName(s.Name), s.Time.UTC().Format("2006-01-02 15:04:05"), age(now.Sub(s.Time)))
	}
	_ = tw.Flush()
	return ExitOK
}

// sanitizeName keeps hostile names from corrupting terminal output.
func sanitizeName(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}

func age(d time.Duration) string {
	switch {
	case d < 0:
		return "in the future"
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

func (a *App) cat(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("cat", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	snap := fs.String("s", "", "snapshot selector: @latest (default), @2024-11-20, @~3d or a snapshot name")
	if err := fs.Parse(args); err != nil || fs.NArg() != 1 {
		_, _ = fmt.Fprintln(a.Err, "usage: strata cat [-s SNAPSHOT] PATH")
		return ExitConfig
	}
	sn, err := core.SelectSnapshot(ctx, b, *snap, a.selectorEnv())
	if err != nil {
		return a.failCode(err)
	}
	rc, err := b.Open(ctx, sn.Name, fs.Arg(0))
	if err != nil {
		return a.failCode(err)
	}
	defer func() { _ = rc.Close() }()
	if _, err := io.Copy(a.Out, rc); err != nil {
		return a.failCode(err)
	}
	return ExitOK
}

func (a *App) backup(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	name := fs.String("name", "", "snapshot name (default: strata-<UTC time>)")
	oneFS := fs.Bool("one-file-system", true, "do not cross filesystem boundaries")
	if err := fs.Parse(args); err != nil || fs.NArg() == 0 {
		_, _ = fmt.Fprintln(a.Err, "usage: strata run [--name N] PATH...")
		return ExitConfig
	}
	if *name == "" {
		*name = "strata-" + a.Now().UTC().Format("20060102T150405Z")
	}
	paths := make([]string, 0, fs.NArg())
	for _, p := range fs.Args() {
		abs, err := filepath.Abs(p)
		if err != nil {
			a.fail(err)
			return ExitConfig
		}
		paths = append(paths, abs)
	}
	res, err := b.Create(ctx, *name, paths, adapter.CreateOptions{OneFileSystem: *oneFS})
	if err != nil {
		return a.failCode(err)
	}
	_, _ = fmt.Fprintf(a.Out, "snapshot %s created: %d files, %d bytes read, %d bytes stored, %s\n",
		sanitizeName(res.Name), res.Files, res.OriginalSize, res.DedupSize, res.Duration.Round(time.Millisecond))
	if res.Warnings {
		_, _ = fmt.Fprintln(a.Err, "warning: some files could not be read; the snapshot is otherwise complete")
		return ExitPartial
	}
	return ExitOK
}
