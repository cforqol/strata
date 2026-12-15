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
	// Restore extracts path (file or directory) from the snapshot into the
	// existing directory destDir as destDir/<last component>.
	Restore(ctx context.Context, snapshot, path, destDir string) (warnings bool, err error)
}

// App wires the commands to their dependencies; every field is injectable.
type App struct {
	Out, Err        io.Writer
	Getenv          func(string) string
	Now             func() time.Time
	Loc             *time.Location                               // zone for date selectors and display; nil means time.Local
	IsTTY           bool                                         // Out is a terminal: enables colour and width handling
	Opener          func(ctx context.Context, path string) error // hands a file to the desktop handler
	TempDir         func() string                                // where `open` keeps temporary copies
	Open            func(Settings, *slog.Logger) (Backend, error)
	LoadConfig      func(path string) (*config.Config, error) // default: config.Load with the process environment
	ConfigPath      func() string                             // default: the XDG location
	Version, Commit string

	json bool // --json for the current Run
}

// New returns an App using the process environment and real borg.
func New(out, errw io.Writer, version, commit string) *App {
	tty := false
	if f, ok := out.(*os.File); ok {
		if st, err := f.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
			tty = true
		}
	}
	return &App{Out: out, Err: errw, Getenv: os.Getenv, Now: time.Now, Open: openBorg, IsTTY: tty,
		Opener: xdgOpen, TempDir: os.TempDir,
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

func (b borgBackend) Restore(ctx context.Context, snapshot, path, destDir string) (bool, error) {
	return b.cl.ExtractTo(ctx, snapshot, path, destDir)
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

const usage = `usage: strata [--repo PATH] [--config FILE] [--passphrase-file FILE] [--json] [--verbose] <command>

Browse
  list                              snapshots, newest first (also what plain "strata" shows)
  ls [-s SEL] [-l] [-H] [-t [-L N]] [PATH]   list a folder (long, human sizes, tree)
  cat [-s SEL] PATH                 write a file's contents to standard output
  get [-s SEL] PATH DEST            copy a file or folder out of a snapshot (never overwrites)
  open [-s SEL] PATH                extract to a temporary place and open with the desktop handler

Backup
  run [--name N] PATH...            back up PATHs into a new snapshot now
  init --repo-path PATH ...         one-time setup; writes the config once (strata init -h)

SEL is a snapshot selector: @latest (default), @2024-11-20, @2024-11-20T15:04, @~3d, or a snapshot name.
The repository comes from --repo or STRATA_REPO, otherwise from the config file.
--json prints a versioned machine-readable document (docs/json-output.md).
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
	asJSON := fs.Bool("json", false, "")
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
	a.json = *asJSON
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
	case "ls":
		run = a.ls
	case "get":
		run = a.get
	case "open":
		run = a.openCmd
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
			return Settings{}, a.unconfigured(), false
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
	return core.Env{Now: a.Now(), Loc: a.loc()}
}

// unconfigured is the designed home screen when no destination exists
// (plan 7.6): it states the situation plainly and prints the setup command.
func (a *App) unconfigured() int {
	const setup = "strata init --repo-path PATH --passphrase-file FILE   (add --host H --user U for a server)"
	if a.json {
		return a.emitJSON("home", map[string]any{"configured": false, "setup_command": setup,
			"config_path": a.ConfigPath()})
	}
	_, _ = fmt.Fprintf(a.Out, `strata is not set up yet: no backup destination is configured.

Set one up (takes about a minute):
  %s

Just looking at an existing Borg repository? No setup is needed:
  strata --repo /path/to/repo list
`, setup)
	return ExitOK
}
