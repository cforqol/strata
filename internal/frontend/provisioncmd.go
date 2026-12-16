// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/cforqol/strata/internal/config"
	"github.com/cforqol/strata/internal/policy"
)

const provisionUsage = `usage: strata provision --admin USER@HOST --dataset-root DATASET --client NAME --pubkey-file FILE
                        [--account NAME] [--history append-only|purgeable] [--storage-retention 400d]
                        [--calendar daily] [--borg-path borg] [--identity KEYFILE]

Sets up the backup server over ssh (needs administrator access, never the backup key):
  - a dataset DATASET-ROOT/NAME (lz4, 1M records, no atime) holding this client's repository
  - a dedicated account whose key may only run the repository service inside that directory
    (no shell, no port or agent forwarding), append-only unless --history purgeable
  - a timer that takes storage snapshots and keeps them for --storage-retention
  - a verification pass reporting every step; --identity also proves the key cannot open a shell
Storage retention must be longer than the retention of every job, or it is refused.
Safe to repeat. Your configuration file is not changed: paste the printed [destination] lines into it.
`

// defaultCaptureIn runs argv with stdin and returns its standard output.
func defaultCaptureIn(ctx context.Context, argv []string, stdin []byte) ([]byte, error) {
	if len(argv) == 0 || argv[0] == "" {
		return nil, errors.New("empty command")
	}
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- argv built from validated input, never a shell string
	cmd.Stdin = bytes.NewReader(stdin)
	cmd.Stdout = &limitedBuffer{buf: &stdout, max: 1 << 20}
	cmd.Stderr = &limitedBuffer{buf: &stderr, max: 4096}
	if err := cmd.Run(); err != nil {
		if s := policy.Excerpt(stderr.String()); s != "" {
			return stdout.Bytes(), fmt.Errorf("%w: %s", err, s)
		}
		return stdout.Bytes(), err
	}
	return stdout.Bytes(), nil
}

func hostOf(target string) string {
	if _, h, ok := strings.Cut(target, "@"); ok {
		return h
	}
	return target
}

func (a *App) provisionCmd(ctx context.Context, cfgPath string, args []string) int {
	fs := flag.NewFlagSet("provision", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	fs.Usage = func() {}
	admin := fs.String("admin", "", "")
	root := fs.String("dataset-root", "", "")
	client := fs.String("client", "", "")
	account := fs.String("account", "", "")
	pubFile := fs.String("pubkey-file", "", "")
	history := fs.String("history", "", "")
	retention := fs.String("storage-retention", "400d", "")
	calendar := fs.String("calendar", "", "")
	borg := fs.String("borg-path", "", "")
	identity := fs.String("identity", "", "")
	if err := fs.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, _ = fmt.Fprint(a.Out, provisionUsage)
		return ExitOK
	} else if err != nil || fs.NArg() != 0 || *root == "" || *client == "" || *pubFile == "" {
		_, _ = fmt.Fprint(a.Err, provisionUsage)
		return ExitConfig
	}
	// The configuration is optional here: it supplies defaults (admin target,
	// history choice, job retentions) when it exists.
	var cfg *config.Config
	if c, err := a.LoadConfig(cfgPath); err == nil {
		cfg = c
	} else if !errors.Is(err, os.ErrNotExist) {
		a.fail(err)
		return ExitConfig
	}
	spec := policy.ProvisionSpec{DatasetRoot: *root, Client: *client, Account: *account, BorgPath: *borg, Calendar: *calendar, AppendOnly: true}
	target := *admin
	if cfg != nil {
		if target == "" {
			target = cfg.Destination.StorageAdmin
		}
		if target == "" && cfg.Destination.Host != "" {
			target = cfg.Destination.Host
		}
		spec.AppendOnly = cfg.Destination.AppendOnly
		for _, j := range cfg.Jobs {
			spec.EngineRetentions = append(spec.EngineRetentions, j.Retention)
		}
	}
	switch *history {
	case "":
	case "append-only":
		spec.AppendOnly = true
	case "purgeable":
		spec.AppendOnly = false
	default:
		a.fail(fmt.Errorf("--history must be append-only or purgeable, not %q", *history))
		return ExitConfig
	}
	if target == "" {
		a.fail(errors.New("no administrator target: pass --admin USER@HOST"))
		return ExitConfig
	}
	if !config.ValidAdminTarget(target) && !config.ValidHost(target) {
		a.fail(fmt.Errorf("--admin %q must look like user@host", target))
		return ExitConfig
	}
	span, err := config.ParseSpan(*retention)
	if err != nil || span <= 0 {
		a.fail(fmt.Errorf("--storage-retention %q must be a positive duration such as 400d", *retention))
		return ExitConfig
	}
	spec.StorageRetention = span
	key, err := readSmall(*pubFile)
	if err != nil {
		a.fail(fmt.Errorf("cannot read the public key: %w", err))
		return ExitConfig
	}
	spec.PubKey = key
	spec.Admin = []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "--", target}
	run := a.CaptureIn
	if run == nil {
		run = defaultCaptureIn
	}
	if *identity != "" {
		host := hostOf(target)
		spec.Probe = func(ctx context.Context, acct string) (string, error) {
			out, err := run(ctx, []string{"ssh", "-i", *identity, "-o", "BatchMode=yes", "-o", "IdentitiesOnly=yes", "-o", "ConnectTimeout=10",
				"--", acct + "@" + host, "echo", policy.ProbeMarker}, nil)
			return string(out), err
		}
	}
	progress := func(s policy.ProvisionStep) {
		if !a.json {
			_, _ = fmt.Fprintf(a.Err, "strata: %s: %s %s\n", s.Name, s.Status, sanitizeName(s.Detail))
		}
	}
	res, err := policy.Provision(ctx, run, spec, progress)
	if a.json {
		fields := map[string]any{"ok": err == nil, "steps": res.Steps, "dataset": res.Dataset, "mountpoint": res.Mountpoint,
			"repo_path": res.RepoPath, "account": res.Account, "timer": res.Timer, "append_only": spec.AppendOnly}
		if err != nil {
			fields["error"] = policy.Excerpt(err.Error())
		}
		if c := a.emitJSON("provision", fields); c != ExitOK {
			return c
		}
		if err != nil {
			return ExitRepo
		}
		return ExitOK
	}
	if err != nil {
		a.fail(err)
		return ExitRepo
	}
	host := hostOf(target)
	if cfg != nil && cfg.Destination.Host != "" {
		host = cfg.Destination.Host
	}
	_, _ = fmt.Fprintf(a.Out, `Server ready. Put this in your configuration file (strata does not edit it):

[destination]
host = %q
user = %q
repo_path = %q
dataset = %q
storage_admin = %q
append_only = %v

Then create the repository: strata init ... --create-repo, and keep the recovery set offline.
Storage snapshots are kept for %s.
`, host, res.Account, res.RepoPath, res.Dataset, target, spec.AppendOnly, span.Round(time.Hour))
	return ExitOK
}

// readSmall reads a small text file (a public key).
func readSmall(path string) (string, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- user-chosen public key file
	if err != nil {
		return "", err
	}
	if len(b) > 16<<10 {
		return "", errors.New("the file is far larger than a public key")
	}
	return string(b), nil
}
