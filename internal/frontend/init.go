// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/cforqol/strata/internal/config"
)

type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

const initUsage = `usage: strata init --repo-path PATH [--host H --user U [--port N]] [--passphrase-file FILE]
                   [--protect PATH]... [--history append-only|purgeable]
                   [--create-repo [--encryption MODE]] [--export-key FILE]

Writes the configuration file once (strata never rewrites it) and prints what you
must keep outside this machine. Local repository: omit --host and --user.

History protection is a choice you make once:
  append-only   a compromised client cannot destroy history; purging a path from history is unavailable
  purgeable     credentials captured by mistake can be purged; history is only as safe as this client
Recommendation: append-only for network-exposed machines, purgeable for machines holding credentials
that may need purging. Default: append-only with --host, purgeable for a local repository.
`

// initCmd is the one-time setup (plan 7.1, 13): validate, write once, optionally
// create the repository and export its key, then print the recovery set.
func (a *App) initCmd(ctx context.Context, cfgPath string, args []string, log *slog.Logger) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	fs.Usage = func() {}
	var in config.InitInput
	var protect stringList
	fs.StringVar(&in.Host, "host", "", "")
	fs.StringVar(&in.User, "user", "", "")
	fs.IntVar(&in.Port, "port", 0, "")
	fs.StringVar(&in.RepoPath, "repo-path", "", "")
	fs.StringVar(&in.PassphraseFile, "passphrase-file", "", "")
	fs.Var(&protect, "protect", "")
	create := fs.Bool("create-repo", false, "")
	mode := fs.String("encryption", "repokey-blake2", "")
	keyOut := fs.String("export-key", "", "")
	history := fs.String("history", "", "")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprint(a.Out, initUsage)
		return ExitOK
	} else if err != nil || fs.NArg() != 0 || in.RepoPath == "" {
		_, _ = fmt.Fprint(a.Err, initUsage)
		return ExitConfig
	}
	switch *history {
	case "":
		in.AppendOnly = in.Host != ""
	case "append-only":
		in.AppendOnly = true
	case "purgeable":
		in.AppendOnly = false
	default:
		a.fail(fmt.Errorf("--history must be append-only or purgeable, not %q", *history))
		return ExitConfig
	}
	for _, p := range protect {
		abs, err := filepath.Abs(p)
		if err != nil {
			a.fail(err)
			return ExitConfig
		}
		in.Protect = append(in.Protect, abs)
	}
	if in.PassphraseFile != "" {
		abs, err := filepath.Abs(in.PassphraseFile)
		if err != nil {
			a.fail(err)
			return ExitConfig
		}
		in.PassphraseFile = abs
	}
	text := config.Render(in)
	cfg, err := config.Parse([]byte(text), cfgPath, config.DefaultEnv())
	if err != nil {
		var ce *config.Error // the text is generated, so a line number would only confuse
		if errors.As(err, &ce) {
			a.fail(errors.New("invalid setup options: " + ce.Msg))
			return ExitConfig
		}
		return a.failCode(err)
	}
	// Refuse early, before anything is created: the file is written last so a
	// failed repository creation never leaves a configuration that blocks a retry.
	if _, err := os.Lstat(cfgPath); err == nil {
		a.fail(fmt.Errorf("%w; strata never rewrites it, edit it by hand or remove it first", config.ErrExists))
		return ExitConfig
	}
	d := cfg.Destination
	created := false
	retryHint := func() {
		if created {
			_, _ = fmt.Fprintln(a.Err, "hint: the repository was already created; run init again without --create-repo")
		}
	}
	if *create || *keyOut != "" {
		b, err := a.Open(Settings{Repo: d.RepoURL(), PassphraseFile: d.PassphraseFile, PassphraseCommand: d.PassphraseCommand}, log)
		if err != nil {
			return a.failCode(err)
		}
		if *create {
			if err := b.InitRepo(ctx, *mode); err != nil {
				return a.failCode(err)
			}
			created = true
			_, _ = fmt.Fprintf(a.Out, "Created repository %s (%s).\n", sanitizeName(d.RepoURL()), *mode)
		}
		if *keyOut != "" {
			abs, err := filepath.Abs(*keyOut)
			if err != nil {
				a.fail(err)
				return ExitConfig
			}
			if err := b.ExportKey(ctx, abs); err != nil {
				code := a.failCode(err)
				retryHint()
				return code
			}
			_, _ = fmt.Fprintf(a.Out, "Exported the repository key to %s. Move it to offline media.\n", sanitizeName(abs))
		}
	}
	if err := config.WriteNew(cfgPath, text); err != nil {
		retryHint()
		if errors.Is(err, config.ErrExists) {
			a.fail(fmt.Errorf("%w; strata never rewrites it, edit it by hand or remove it first", err))
		} else {
			a.fail(err)
		}
		return ExitConfig
	}
	_, _ = fmt.Fprintf(a.Out, "Wrote %s (mode 0600).\n", cfgPath)
	a.printHistoryChoice(d, *history == "")
	a.printRecoverySet(d, *keyOut != "")
	return ExitOK
}

// printHistoryChoice states the trade-off of plan 9.4 plainly, once, at setup.
func (a *App) printHistoryChoice(d config.Destination, defaulted bool) {
	mode, gain, lose := "purgeable", "purging credentials from history stays possible", "history is only as safe as this client"
	if d.AppendOnly {
		mode, gain, lose = "append-only", "a compromised client cannot destroy history", "purging a path from history is unavailable"
	}
	how := ""
	if defaulted {
		how = " (the default; choose with --history)"
	}
	_, _ = fmt.Fprintf(a.Out, "\nHistory protection: %s%s. Gain: %s. Cost: %s.\nTo change it, edit append_only in the configuration file (and the server key restriction).\n", mode, how, gain, lose)
}

// printRecoverySet is the entire disaster-recovery dependency set (plan 13),
// which must appear in the setup output.
func (a *App) printRecoverySet(d config.Destination, keyExported bool) {
	where := d.RepoURL()
	if d.Host != "" {
		where = fmt.Sprintf("%s@%s:%s", d.User, d.Host, d.RepoPath)
	}
	key := "run `strata init --export-key FILE` on a new config, or `borg key export`, and store it offline"
	if keyExported {
		key = "the exported key file above, stored on offline media"
	}
	_, _ = fmt.Fprintf(a.Out, `
KEEP THESE THREE THINGS OUTSIDE THIS MACHINE (it is everything you need if the disk is lost):
  1. The passphrase: in a password manager AND on paper.
  2. Server address, account and repository path: %s
  3. The repository key export: %s

WARNING: if you lose both the passphrase and this computer, your backups cannot be recovered.
Next: strata run PATH...   (or add a [[job]] to the config)
`, sanitizeName(where), key)
}
