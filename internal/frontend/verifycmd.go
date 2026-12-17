// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/cforqol/strata/internal/config"
	"github.com/cforqol/strata/internal/policy"
)

// verifier is implemented by backends that can verify the repository.
type verifier interface{ VerifyRepo() policy.VerifyRepo }

// notifier builds the notification channels from the configuration. The
// journal is the standard error of an unattended run; on a terminal the user
// already sees the report, so it is not repeated.
func (a *App) notifier(cfg *config.Config) (*policy.Notifier, error) {
	n := &policy.Notifier{State: policy.StateStore{Path: a.cur.StatePath}, Now: a.Now}
	if !a.IsTTY {
		n.Journal = policy.JournalWriter(a.Err)
	}
	if cfg == nil {
		return n, nil
	}
	run := a.RunCmd
	if run == nil {
		run = defaultRunCmd
	}
	if cfg.Notify.Desktop {
		n.Desktop = policy.DesktopSender(run)
	}
	if cfg.Notify.Webhook != "" {
		send, err := policy.WebhookSender(cfg.Notify.Webhook, func() string { h, _ := os.Hostname(); return h }, a.HTTP)
		if err != nil {
			return nil, err
		}
		n.Webhook = send
	}
	return n, nil
}

// deliver sends notifications and reports channel failures (never the webhook address).
func (a *App) deliver(ctx context.Context, cfg *config.Config, nts []policy.Notification) {
	if len(nts) == 0 {
		return
	}
	n, err := a.notifier(cfg)
	if err != nil {
		_, _ = fmt.Fprintln(a.Err, "warning: notifications are not delivered:", sanitizeText(policy.Excerpt(err.Error())))
		return
	}
	for _, nt := range nts {
		res := n.Notify(ctx, nt)
		for _, e := range res.ChannelErr {
			_, _ = fmt.Fprintln(a.Err, "warning: notification channel failed:", sanitizeText(e))
		}
	}
}

const verifyUsage = `usage: strata verify [--structure] [--full] [--drill] | strata verify --due

  --structure   repository structure check (weekly): metadata corruption, minutes
  --full        read and verify all data (monthly): bit rot and storage failure, can take hours
  --drill       restore a size-stratified sample and compare it (weekly): the check that matters
  --due         run whatever is due by cadence (what the verification timer runs)
`

// verifyCmd is `strata verify` (plan 16).
func (a *App) verifyCmd(ctx context.Context, b Backend, args []string) int {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	fs.SetOutput(a.Err)
	fs.Usage = func() {}
	structure := fs.Bool("structure", false, "")
	full := fs.Bool("full", false, "")
	drill := fs.Bool("drill", false, "")
	due := fs.Bool("due", false, "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 || (*due && (*structure || *full || *drill)) || (!*due && !*structure && !*full && !*drill) {
		_, _ = fmt.Fprint(a.Err, verifyUsage)
		return ExitConfig
	}
	v, ok := b.(verifier)
	if !ok {
		a.fail(errors.New("this backend cannot verify"))
		return ExitConfig
	}
	if a.cur.LockPath != "" {
		unlock, got, err := policy.FileLock(a.cur.LockPath)
		if err != nil {
			a.fail(err)
			return ExitRepo
		}
		if !got {
			if a.json {
				return a.emitJSON("verify", map[string]any{"skipped": "another strata run is active", "tiers": []any{}, "exit_code": ExitOK})
			}
			_, _ = fmt.Fprintln(a.Out, "another strata run is active; try again later")
			return ExitOK
		}
		defer unlock()
	}
	store := policy.StateStore{Path: a.cur.StatePath}
	var tiers []policy.Tier
	if *due {
		st, _ := store.Load()
		tiers = policy.Due(st, a.Now())
	} else {
		for tier, want := range map[policy.Tier]bool{policy.TierDrill: *drill, policy.TierStructure: *structure, policy.TierFull: *full} {
			if want {
				tiers = append(tiers, tier)
			}
		}
		tiers = orderTiers(tiers)
	}
	vf := &policy.Verifier{Repo: v.VerifyRepo(), State: store, Now: a.Now,
		Drill: func(ctx context.Context) error {
			if snaps, err := b.Snapshots(ctx); err == nil && len(snaps) == 0 {
				return nil // nothing to restore yet; not a verification failure
			}
			rep, err := a.runDrill(ctx, b, "", 3, 0)
			if err != nil {
				return err
			}
			if len(rep.Failures) > 0 {
				f := rep.Failures[0]
				return fmt.Errorf("%d of %d sampled files did not restore (first: /%s: %s)", len(rep.Failures), rep.Checked, f.Path, f.Reason)
			}
			return nil
		}}
	results := vf.Run(ctx, tiers)
	code := ExitOK
	var failed []string
	for _, r := range results {
		if r.Err != nil {
			code = ExitRepo
			failed = append(failed, string(r.Tier)+": "+policy.Excerpt(r.Err.Error()))
		}
	}
	if len(failed) > 0 && ctx.Err() == nil {
		a.deliver(ctx, a.cur.Config, []policy.Notification{{Event: policy.EventVerifyFailure, At: a.Now(),
			Title: "strata: repository verification failed", Body: policy.Excerpt(strings.Join(failed, "; "))}})
	}
	if ctx.Err() != nil {
		return ExitInterrupted
	}
	return a.printVerify(results, tiers, code)
}

func orderTiers(in []policy.Tier) []policy.Tier {
	var out []policy.Tier
	for _, t := range []policy.Tier{policy.TierDrill, policy.TierStructure, policy.TierFull} {
		for _, w := range in {
			if w == t {
				out = append(out, t)
			}
		}
	}
	return out
}

func (a *App) printVerify(results []policy.TierResult, wanted []policy.Tier, code int) int {
	if a.json {
		type tr struct {
			Tier    string  `json:"tier"`
			Result  string  `json:"result"`
			Error   string  `json:"error,omitempty"`
			Seconds float64 `json:"duration_seconds"`
		}
		out := make([]tr, len(results))
		for i, r := range results {
			out[i] = tr{Tier: string(r.Tier), Result: r.Result, Seconds: r.Elapsed.Seconds()}
			if r.Err != nil {
				out[i].Error = policy.Excerpt(r.Err.Error())
			}
		}
		if c := a.emitJSON("verify", map[string]any{"tiers": out, "exit_code": code}); c != ExitOK {
			return c
		}
		return code
	}
	if len(wanted) == 0 {
		_, _ = fmt.Fprintln(a.Out, "nothing is due: every verification tier ran within its cadence")
		return ExitOK
	}
	for _, r := range results {
		if r.Err != nil {
			_, _ = fmt.Fprintf(a.Out, "%-9s FAILED  %s\n", r.Tier, sanitizeName(policy.Excerpt(r.Err.Error())))
		} else {
			_, _ = fmt.Fprintf(a.Out, "%-9s ok      %s\n", r.Tier, r.Elapsed.Round(time.Millisecond))
		}
	}
	return code
}
