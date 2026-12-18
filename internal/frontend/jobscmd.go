// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/cforqol/strata/internal/config"
	"github.com/cforqol/strata/internal/policy"
)

// operator is implemented by backends that can run jobs: it hands the
// policy layer the engine operations it needs.
type operator interface{ PolicyRepo() policy.Repo }

// jobsFromConfig maps the validated configuration onto policy jobs.
func jobsFromConfig(c *config.Config) []policy.Job {
	out := make([]policy.Job, len(c.Jobs))
	for i, j := range c.Jobs {
		out[i] = policy.Job{Name: j.Name, Paths: j.Paths, Exclude: j.Exclude, Retention: j.Retention,
			Compression: j.Compression, PreHook: j.PreHook, PostHook: j.PostHook}
	}
	return out
}

func defaultDial(ctx context.Context, addr string) error {
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return err
	}
	return c.Close()
}

// defaultRunCmd runs argv (no shell) and returns a bounded excerpt of its
// standard error on failure.
func defaultRunCmd(ctx context.Context, argv []string) error {
	if len(argv) == 0 || argv[0] == "" {
		return errors.New("empty command")
	}
	var stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) // #nosec G204 -- argv comes from the user's own configuration, never a shell string
	cmd.Stderr = &limitedBuffer{buf: &stderr, max: 4096}
	if err := cmd.Run(); err != nil {
		if s := policy.Excerpt(stderr.String()); s != "" {
			return fmt.Errorf("%w: %s", err, s)
		}
		return err
	}
	return nil
}

// limitedBuffer keeps at most max bytes and discards the rest.
type limitedBuffer struct {
	buf *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if room := l.max - l.buf.Len(); room > 0 {
		l.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func sleepFor(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// availability builds the probe-and-wake sequence for the destination.
func (a *App) availability(d config.Destination) (*policy.Availability, error) {
	dial, run, sleep := a.Dial, a.RunCmd, a.Sleep
	if dial == nil {
		dial = defaultDial
	}
	if run == nil {
		run = defaultRunCmd
	}
	if sleep == nil {
		sleep = sleepFor
	}
	probe := func(ctx context.Context) error {
		if d.Host == "" {
			if _, err := os.Stat(d.RepoPath); err != nil {
				return fmt.Errorf("repository location %s is not available (is the drive mounted?)", d.RepoPath)
			}
			return nil
		}
		port := d.Port
		if port == 0 {
			port = 22
		}
		return dial(ctx, net.JoinHostPort(d.Host, strconv.Itoa(port)))
	}
	relay := func(ctx context.Context, host, mac, bc string) error {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		return run(ctx, []string{"ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "--", host, "wakeonlan", "-i", bc, mac})
	}
	wake, err := policy.NewWake(policy.WakeConfig{HardwareAddr: d.HardwareAddr, Broadcast: d.Broadcast, Host: d.Host, Relay: d.WakeRelay}, policy.UDPSender, relay)
	if err != nil {
		return nil, err
	}
	timeout := d.WakeTimeout
	if timeout <= 0 {
		timeout = config.DefaultWakeTimeout
	}
	return &policy.Availability{Probe: probe, Wake: wake, Sleep: sleep, Now: a.Now, Interval: 5 * time.Second, Timeout: timeout,
		RelayConfigured: d.WakeRelay != "",
		Progress: func(el time.Duration) {
			if !a.json {
				_, _ = fmt.Fprintf(a.Err, "strata: waiting for the destination to wake: %s\n", el.Round(time.Second))
			}
		}}, nil
}

// runJobs is `strata run` without paths: every configured job (or the named
// ones) through the run sequence of plan 8.2.
func (a *App) runJobs(ctx context.Context, b Backend, names string) int {
	cfg := a.cur.Config
	if cfg == nil {
		a.fail(errors.New("no jobs configured: pass PATH... to back up ad hoc, or define [[job]] sections in the configuration file"))
		return ExitConfig
	}
	op, ok := b.(operator)
	if !ok {
		a.fail(errors.New("this backend cannot run jobs"))
		return ExitConfig
	}
	var want []string
	for _, n := range strings.Split(names, ",") {
		if n = strings.TrimSpace(n); n != "" {
			want = append(want, n)
		}
	}
	jobs, err := policy.SelectJobs(jobsFromConfig(cfg), want)
	if err != nil {
		a.fail(err)
		return ExitConfig
	}
	avail, err := a.availability(cfg.Destination)
	if err != nil {
		a.fail(err)
		return ExitConfig
	}
	run := a.RunCmd
	if run == nil {
		run = defaultRunCmd
	}
	r := &policy.Runner{
		Repo: op.PolicyRepo(), Avail: avail, Where: whereOf(cfg.Destination), State: policy.StateStore{Path: a.cur.StatePath},
		Hooks: run, Now: a.Now, PathExists: func(p string) bool { _, err := os.Stat(p); return err == nil },
		Mounts: a.mountTable,
	}
	if a.cur.LockPath != "" {
		r.Lock = func() (func(), bool, error) { return policy.FileLock(a.cur.LockPath) }
	}
	if cfg.Destination.Host == "" {
		r.Capacity = func(context.Context) (policy.Usage, error) { return policy.LocalUsage(cfg.Destination.RepoPath) }
	}
	if ib, ok := b.(indexed); ok && ib.IndexFS() != nil {
		r.Index = func(ctx context.Context) error {
			ib, snaps, err := a.prepareIndex(ctx, b)
			if err != nil {
				return err
			}
			return ib.IndexFS().Store().IndexMissing(ctx, ib.IndexSource(), snaps, nil)
		}
	}
	a.warnActiveMount()
	for _, w := range cfg.Warnings {
		_, _ = fmt.Fprintf(a.Err, "strata: warning: %s\n", sanitizeName(w))
	}
	for _, n := range cfg.OverlayOrphans {
		_, _ = fmt.Fprintf(a.Err, "strata: warning: the overlay has entries for job %s, which the configuration no longer defines; they are ignored\n", sanitizeName(n))
	}
	rep, err := r.Run(ctx, jobs)
	if err != nil {
		return a.failCode(err)
	}
	code := a.printRun(rep)
	a.deliver(ctx, cfg, policy.FromReport(rep, a.Now()))
	return code
}

func whereOf(d config.Destination) string {
	switch {
	case d.Dataset != "":
		return "the destination dataset " + d.Dataset
	case d.Host != "":
		return "the destination " + d.Host
	}
	return "the destination volume " + d.RepoPath
}

type jsonJobResult struct {
	Job      string       `json:"job"`
	Result   string       `json:"result"`
	Snapshot jsonSnapshot `json:"snapshot,omitempty"`
	Stored   int64        `json:"stored_size,omitempty"`
	Seconds  float64      `json:"duration_seconds,omitempty"`
	Error    string       `json:"error,omitempty"`
	Detail   string       `json:"detail,omitempty"`
}

func (a *App) printRun(rep policy.Report) int {
	if rep.Busy {
		if a.json {
			return a.emitJSON("run", map[string]any{"busy": true, "exit_code": ExitOK, "jobs": []any{}, "stages": rep.Stages, "warnings": []string{}})
		}
		_, _ = fmt.Fprintln(a.Out, "another strata run is active; nothing was done")
		return ExitOK
	}
	if a.json {
		jobs := make([]jsonJobResult, len(rep.Jobs))
		for i, j := range rep.Jobs {
			jr := jsonJobResult{Job: j.Job, Result: j.Result, Detail: j.Detail}
			if j.Result == policy.ResultOK || j.Result == policy.ResultWarning {
				jr.Snapshot = jsonSnapshot{Name: j.Snapshot.Name, ID: j.Snapshot.ID}
				jr.Stored, jr.Seconds = j.Snapshot.DedupSize, j.Snapshot.Duration.Seconds()
			}
			if j.Err != nil {
				jr.Error = policy.Excerpt(j.Err.Error())
			}
			jobs[i] = jr
		}
		fatal := ""
		if rep.Fatal != nil {
			fatal = policy.Excerpt(rep.Fatal.Error())
		}
		stages := make([]map[string]string, len(rep.Stages))
		for i, s := range rep.Stages {
			stages[i] = map[string]string{"stage": s.Stage, "status": s.Status, "detail": s.Detail}
		}
		if c := a.emitJSON("run", map[string]any{"busy": false, "jobs": jobs, "stages": stages, "warnings": nonNil(rep.Warnings),
			"fatal": fatal, "exit_code": rep.Exit}); c != ExitOK {
			return c
		}
		return rep.Exit
	}
	for _, w := range rep.Warnings {
		_, _ = fmt.Fprintln(a.Err, "warning:", sanitizeName(w))
	}
	if rep.Fatal != nil {
		a.fail(rep.Fatal)
		if errors.Is(rep.Fatal, policy.ErrUnreachable) {
			_, _ = fmt.Fprintln(a.Err, "hint: check the server and network, or raise wake_timeout in the configuration")
		}
		return rep.Exit
	}
	tw := tabwriter.NewWriter(a.Out, 0, 4, 2, ' ', 0)
	for _, j := range rep.Jobs {
		switch j.Result {
		case policy.ResultOK, policy.ResultWarning:
			note := ""
			if j.Result == policy.ResultWarning {
				note = "  (" + j.Detail + ")"
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\t%s stored\t%s%s\n", sanitizeName(j.Job), j.Result, sanitizeName(j.Snapshot.Name),
				humanSize(j.Snapshot.DedupSize), j.Snapshot.Duration.Round(time.Millisecond), note)
		default:
			why := j.Detail
			if j.Err != nil {
				why = policy.Excerpt(j.Err.Error())
			}
			_, _ = fmt.Fprintf(tw, "%s\t%s\t%s\n", sanitizeName(j.Job), j.Result, sanitizeName(why))
		}
	}
	_ = tw.Flush()
	for _, s := range rep.Stages {
		if s.Status == policy.StageFailed || s.Status == policy.StageDeferred {
			_, _ = fmt.Fprintf(a.Err, "stage %s %s: %s\n", s.Stage, s.Status, sanitizeName(s.Detail))
		}
	}
	return rep.Exit
}

// healthStrip prints the compact per-job health lines beneath the snapshot
// list (plan 8.6); nothing when no run has been recorded.
func (a *App) healthStrip(st style) {
	if a.cur.StatePath == "" {
		return
	}
	state, _ := policy.StateStore{Path: a.cur.StatePath}.Load()
	jobs := state.Sorted()
	if len(jobs) == 0 {
		return
	}
	_, _ = fmt.Fprintln(a.Out)
	tw := tabwriter.NewWriter(a.Out, 0, 4, 2, ' ', 0)
	now := a.Now()
	for _, j := range jobs {
		last := "never succeeded"
		if !j.LastSuccess.IsZero() {
			last = "last success " + age(now.Sub(j.LastSuccess))
		}
		res := j.Result
		switch j.Result {
		case policy.ResultOK:
			res = st.paint("32", "ok")
		case policy.ResultFailed:
			res = st.paint("31", "FAILED")
		case policy.ResultWarning, policy.ResultSkipped:
			res = st.paint("33", j.Result)
		}
		line := fmt.Sprintf("%s\t%s\t%s\t%s stored\t%.0fs", sanitizeName(j.Job), res, last, humanSize(j.Bytes), j.DurationSecs)
		if j.Error != "" {
			line += "\t" + truncate(sanitizeName(j.Error), 60)
		}
		_, _ = fmt.Fprintln(tw, line)
	}
	_ = tw.Flush()
}

// statusCmd is `strata status`: the health record on its own.
func (a *App) statusCmd(_ context.Context, _ Backend, args []string) int {
	if len(args) != 0 {
		_, _ = fmt.Fprintln(a.Err, "usage: strata status")
		return ExitConfig
	}
	state, err := policy.StateStore{Path: a.cur.StatePath}.Load()
	if err != nil {
		_, _ = fmt.Fprintln(a.Err, "warning:", sanitizeText(err.Error()))
	}
	if a.json {
		return a.emitJSON("status", map[string]any{"jobs": state.Sorted()})
	}
	if len(state.Jobs) == 0 {
		_, _ = fmt.Fprintln(a.Out, "no job has run yet; run `strata run` to make the first snapshot")
		return ExitOK
	}
	a.healthStrip(a.style())
	return ExitOK
}
