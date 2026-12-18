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
	"net/http"
	"os"
	"time"

	"github.com/cforqol/strata/internal/adapter"
	"github.com/cforqol/strata/internal/config"
	"github.com/cforqol/strata/internal/core"
	"github.com/cforqol/strata/internal/index"
	"github.com/cforqol/strata/internal/policy"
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
	// IndexPath is the index file; empty disables the index entirely.
	IndexPath string
	// AutoIndex lets commands start a detached background indexer after a
	// fall-through (config index.auto_update).
	AutoIndex bool
	// Config is the loaded configuration (nil when the repository came from flags).
	Config *config.Config
	// StatePath and LockPath hold the run record and the local run lock.
	StatePath, LockPath string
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
	LoadConfig      func(path string) (*config.Config, error)                              // default: config.Load with the process environment
	ConfigPath      func() string                                                          // default: the XDG location
	IndexPath       func() string                                                          // default index file; nil disables the index unless the config names one
	Spawn           func(args []string) error                                              // starts a detached `strata` with args; nil disables background indexing
	OverlayPath     func() string                                                          // the tool-owned overlay written by add and rm
	StatePath       func() string                                                          // default: the XDG state location of the run record
	LockPath        func() string                                                          // default: the XDG state location of the run lock
	Dial            func(ctx context.Context, addr string) error                           // reachability probe of a remote destination
	MountInfo       func() string                                                          // mount table text (default: the kernel mountinfo); injectable for tests
	RunCmd          func(ctx context.Context, argv []string) error                         // runs hooks and the wake relay (argv, never a shell)
	Sleep           func(ctx context.Context, d time.Duration) error                       // waits between wake polls
	CaptureIn       func(ctx context.Context, argv []string, stdin []byte) ([]byte, error) // runs a command with input (server provisioning)
	Capture         func(ctx context.Context, argv []string) ([]byte, error)               // runs a command and returns its output (storage snapshots)
	Storage         func(d config.Destination) policy.Storage                              // overrides the storage layer; nil builds ZFS from the configuration
	Mounted         func(d config.Destination) string                                      // why the repository counts as mounted, "" when it does not
	UnitDir         func() string                                                          // systemd user unit directory
	Exe             func() (string, error)                                                 // path of this executable, for the unit files
	PowerDir        func() string                                                          // kernel power-supply directory
	HTTP            *http.Client                                                           // webhook client; nil means one with a 10 s timeout
	In              io.Reader                                                              // standard input of the interactive shell
	Raw             func(in io.Reader) (on func() func(), ok bool)                         // puts a terminal in raw mode; nil disables line editing
	Version, Commit string

	json bool     // --json for the current Run
	cur  Settings // resolved settings of the current Run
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
		IndexPath:  func() string { return config.DefaultEnv().DefaultIndexPath() },
		Spawn:      spawnDetached,
		In:         os.Stdin, Raw: rawTerminal,
		UnitDir:     func() string { return config.DefaultEnv().UnitDir() },
		Exe:         func() (string, error) { p, err := os.Executable(); return p, err },
		StatePath:   func() string { return config.DefaultEnv().DefaultStatePath() },
		OverlayPath: func() string { return config.DefaultEnv().OverlayPath() },
		LockPath:    func() string { return config.DefaultEnv().DefaultLockPath() },
		Version:     version, Commit: commit}
}

type borgBackend struct {
	core.FS // the indexed core when the index is available, else the direct one
	cl      *adapter.Client
	idx     *index.FS
}

// IndexFS and IndexSource let the index commands reach the index.
func (b borgBackend) IndexFS() *index.FS        { return b.idx }
func (b borgBackend) IndexSource() index.Source { return b.cl }

// VerifyRepo hands the policy layer the engine's checks.
func (b borgBackend) VerifyRepo() policy.VerifyRepo { return b.cl }

// PolicyRepo hands the policy layer the engine operations a run needs.
func (b borgBackend) PolicyRepo() policy.Repo { return b.cl }

// LiveLocks reports who may hold the repository (see adapter.Client.LiveLocks).
func (b borgBackend) LiveLocks() ([]adapter.LockOwner, error) { return b.cl.LiveLocks() }

// Mount and Unmount expose the repository as a filesystem.
func (b borgBackend) Mount(ctx context.Context, archive, mp string) error {
	return b.cl.Mount(ctx, archive, mp)
}
func (b borgBackend) Unmount(ctx context.Context, mp string) error { return b.cl.Unmount(ctx, mp) }

// PurgeRepo hands the policy layer what a purge or forget needs.
func (b borgBackend) PurgeRepo() policy.PurgeRepo { return b.cl }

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
	return newBorg(cl, s.IndexPath, log), nil
}

// newBorg assembles the backend over cl: the indexed core when indexPath is
// set and the index opens, the direct core otherwise.
func newBorg(cl *adapter.Client, indexPath string, log *slog.Logger) borgBackend {
	direct := core.NewDirect(cl, log)
	be := borgBackend{FS: direct, cl: cl}
	if indexPath == "" {
		return be
	}
	store, err := index.Open(indexPath, log)
	if err != nil {
		// The index is disposable: never let it stop the core from working.
		log.Warn("index unavailable; answering from the repository", "err", err)
		return be
	}
	be.idx = index.NewFS(store, direct, log)
	be.FS = be.idx
	return be
}

const usage = `usage: strata [--repo PATH] [--config FILE] [--passphrase-file FILE] [--json] [--verbose] <command>

Browse
  list                              snapshots, newest first (also what plain "strata" shows)
  ls [-s SEL] [-l] [-H] [-t [-L N]] [PATH]   list a folder (long, human sizes, tree)
  cat [-s SEL] PATH                 write a file's contents to standard output
  get [-s SEL] PATH DEST            copy a file or folder out of a snapshot (never overwrites)
  open [-s SEL] PATH                extract to a temporary place and open with the desktop handler
  find [-p] [filters] QUERY         search names across all snapshots (strata find -h)
  history PATH                      every version of a path, including where it vanished

Verify and maintain
  drill [-s SEL] [-n N]             restore a size-stratified sample to a temporary place and verify it
  index [--status|--rebuild]        build or inspect the search index (it builds itself when needed)
  compare [-L N] SEL_A SEL_B [PATH]  what differs between two snapshots (strata compare -h)

Backup
  run [--job A,B]                   run the configured jobs now (snapshot, retention, verify)
  run [--name N] PATH...            back up PATHs into a new snapshot now (ad hoc)
  status                            last attempt and last success of every job
  wake                              wake the destination and wait until it answers
  reindex                           discard the search index and build it again (same as index --rebuild)
  diagnose                          read-only health check with the command that fixes each finding
  verify [--due|--structure|--full|--drill]   check the repository (weekly structure, monthly full, weekly restore drill)
  add [--job J] PATH...             protect another folder from the next snapshot on (tool-owned overlay)
  rm [--job J] PATH...              stop protecting a path in future snapshots (history is kept)
  provision --admin U@H ...         set up the backup server over ssh: dataset, restricted account, snapshot timer (strata provision -h)
  mount [-s SEL | --all] DIR        expose a snapshot (or all) as a read-only filesystem; strata unmount DIR (strata mount -h)
  forget SNAPSHOT                   delete exactly one snapshot (asks you to restate its name; strata forget -h)
  purge PATH                        remove a path from EVERY snapshot (credentials; asks you to restate the path; strata purge -h)
  schedule install|show|remove      systemd timers for runs and verification (strata schedule -h)
  shell                             interactive session: cd, ls, snapshot switching, Tab completion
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
	if cmd == "add" || cmd == "rm" {
		return a.editCmd(cmd, a.configPath(*cfgFlag), cargs)
	}
	if cmd == "provision" {
		return a.provisionCmd(ctx, a.configPath(*cfgFlag), cargs)
	}
	if cmd == "schedule" {
		return a.scheduleCmd(ctx, a.configPath(*cfgFlag), cargs)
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
	case "find":
		run = a.findCmd
	case "history":
		run = a.historyCmd
	case "drill":
		run = a.drillCmd
	case "index":
		run = a.indexCmd
	case "reindex":
		run = func(ctx context.Context, b Backend, args []string) int {
			return a.indexCmd(ctx, b, append([]string{"--rebuild"}, args...))
		}
	case "compare":
		run = a.compareCmd
	case "wake":
		run = a.wakeCmd
	case "status":
		run = a.statusCmd
	case "verify":
		run = a.verifyCmd
	case "diagnose":
		run = a.diagnoseCmd
	case "mount":
		run = a.mountCmd
	case "unmount", "umount":
		run = a.unmountCmd
	case "forget":
		run = a.forgetCmd
	case "purge":
		run = a.purgeCmd
	case "shell", "sh":
		run = a.shellCmd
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
	a.cur = st
	a.warnConfig(cmd)
	code = run(ctx, b, cargs)
	a.scheduleIndexing(b, st, globals(*repo, *pass, *cfgFlag), cmd)
	return code
}

// warnConfig prints findings about the configuration once per command, before
// it runs (not for machine-readable output nor the interactive shell).
func (a *App) warnConfig(cmd string) {
	cfg := a.cur.Config
	if cfg == nil || a.json || cmd == "shell" || cmd == "sh" {
		return
	}
	for _, w := range cfg.Warnings {
		_, _ = fmt.Fprintf(a.Err, "strata: warning: %s\n", sanitizeName(w))
	}
	for _, n := range cfg.OverlayOrphans {
		_, _ = fmt.Fprintf(a.Err, "strata: warning: the overlay has entries for job %s, which the configuration no longer defines; they are ignored\n", sanitizeName(n))
	}
}

// globals are the flags a detached child needs to find the same repository.
func globals(repo, pass, cfg string) []string {
	var g []string
	for _, f := range [][2]string{{"--repo", repo}, {"--passphrase-file", pass}, {"--config", cfg}} {
		if f[1] != "" {
			g = append(g, f[0], f[1])
		}
	}
	return g
}

// scheduleIndexing starts the detached background indexer when a command had
// to answer from the repository because snapshots were unindexed (plan 5.5).
func (a *App) scheduleIndexing(b Backend, st Settings, global []string, cmd string) {
	ib, ok := b.(indexed)
	if !ok || ib.IndexFS() == nil || a.Spawn == nil || !st.AutoIndex || cmd == "index" {
		return
	}
	if len(ib.IndexFS().Pending()) == 0 {
		return
	}
	if err := a.Spawn(append(append([]string{}, global...), "index", "--background")); err != nil {
		_, _ = fmt.Fprintln(a.Err, "strata: could not start background indexing:", sanitizeText(err.Error()))
	}
}

// settings resolves where the repository is: flags and environment win, then
// the configuration file. ok=false means code is the exit status to return
// (including the designed "not configured" screen, plan 7.6).
func (a *App) settings(repo, pass, cfgFlag string, home bool) (Settings, int, bool) {
	idxPath := ""
	if a.IndexPath != nil && a.Getenv("STRATA_NO_INDEX") == "" {
		idxPath = a.IndexPath()
	}
	if repo != "" {
		return Settings{Repo: repo, PassphraseFile: pass, IndexPath: idxPath, AutoIndex: true, StatePath: a.statePath(), LockPath: a.lockPath()}, 0, true
	}
	path, explicit := cfgFlag, cfgFlag != ""
	if !explicit {
		path = a.ConfigPath()
	}
	cfg, err := a.LoadConfig(path)
	switch {
	case err == nil:
		d := cfg.Destination
		s := Settings{Repo: d.RepoURL(), PassphraseFile: d.PassphraseFile, PassphraseCommand: d.PassphraseCommand,
			IndexPath: idxPath, AutoIndex: cfg.Index.AutoUpdate, Config: cfg, StatePath: a.statePath(), LockPath: a.lockPath()}
		if idxPath != "" && cfg.Index.Path != "" {
			s.IndexPath = cfg.Index.Path
		}
		return s, 0, true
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

func (a *App) statePath() string {
	if a.StatePath != nil {
		return a.StatePath()
	}
	return ""
}

func (a *App) lockPath() string {
	if a.LockPath != nil {
		return a.LockPath()
	}
	return ""
}

func (a *App) configPath(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	return a.ConfigPath()
}

// fail prints err; names inside it may come from a snapshot, so control characters are neutralised.
func (a *App) fail(err error) { _, _ = fmt.Fprintln(a.Err, "strata:", sanitizeText(err.Error())) }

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
	case errors.Is(err, adapter.KindUnreachable), errors.Is(err, adapter.KindTimeout), errors.Is(err, context.DeadlineExceeded):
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
