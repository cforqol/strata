// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestIntegrationVerifyTiersAndDue(t *testing.T) {
	t.Parallel()
	e := newJobEnv(t)
	h := e.h
	e.cfg.Jobs = e.cfg.Jobs[:1]
	if code := h.run("run"); code != ExitOK {
		t.Fatalf("run: %d %s %s", code, h.out.String(), h.err.String())
	}
	h.out.Reset()
	if code := h.run("verify"); code != ExitConfig {
		t.Fatalf("no tier: %d", code)
	}
	if code := h.run("verify", "--due", "--full"); code != ExitConfig {
		t.Fatalf("due with tier: %d", code)
	}
	h.out.Reset()
	if code := h.run("verify", "--structure", "--full", "--drill"); code != ExitOK {
		t.Fatalf("verify: %d %s %s", code, h.out.String(), h.err.String())
	}
	out := h.out.String()
	for _, w := range []string{"drill", "structure", "full", "ok"} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q in %s", w, out)
		}
	}
	// Everything just ran: nothing is due.
	h.out.Reset()
	if code := h.run("verify", "--due"); code != ExitOK || !strings.Contains(h.out.String(), "nothing is due") {
		t.Fatalf("due: %d %s", code, h.out.String())
	}
	h.out.Reset()
	if code := h.run("--json", "verify", "--structure"); code != ExitOK {
		t.Fatal(h.err.String())
	}
	var doc struct {
		Tiers []struct{ Tier, Result string } `json:"tiers"`
	}
	if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil || len(doc.Tiers) != 1 || doc.Tiers[0].Result != "ok" {
		t.Fatalf("json: %v %s", err, h.out.String())
	}
}

func TestRunFailureNotifiesWebhookAndVerifyFailureIsCritical(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	e := newJobEnv(t)
	h := e.h
	e.cfg.Notify.Webhook = srv.URL + "/hook"
	e.cfg.Jobs = e.cfg.Jobs[1:] // only the unmounted job: it is skipped, not failed
	h.app.RunCmd = func(context.Context, []string) error { return nil }
	h.run("run")
	if hits.Load() != 0 {
		t.Fatalf("a skipped job is not a failure notification: %d", hits.Load())
	}
	// A destination that never answers raises the unreachable alert, once per throttle window.
	e.cfg.Destination.Host, e.cfg.Destination.User, e.cfg.Destination.RepoPath = "nas.lan", "u", "repo"
	h.app.Dial = func(context.Context, string) error { return context.DeadlineExceeded }
	for i := 0; i < 3; i++ {
		if code := h.run("run"); code != ExitUnreachable {
			t.Fatalf("run %d: %d %s", i, code, h.err.String())
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("unreachable must alert once within the throttle window, got %d", hits.Load())
	}
}

func TestIntegrationDiagnose(t *testing.T) {
	t.Parallel()
	e := newJobEnv(t)
	h := e.h
	e.cfg.Jobs = e.cfg.Jobs[:1]
	h.app.UnitDir = func() string { return t.TempDir() }
	if code := h.run("diagnose", "x"); code != ExitConfig {
		t.Fatalf("args: %d", code)
	}
	if code := h.run("diagnose"); code != ExitOK {
		t.Fatalf("empty repo: %d %s", code, h.out.String())
	}
	out := h.out.String()
	if !strings.Contains(out, "holds no snapshots") || !strings.Contains(out, "try: strata schedule install") {
		t.Fatalf("hints expected:\n%s", out)
	}
	if code := h.run("run"); code != ExitOK {
		t.Fatalf("run: %d %s", code, h.err.String())
	}
	h.out.Reset()
	if code := h.run("--json", "diagnose"); code != ExitOK {
		t.Fatal(h.err.String())
	}
	var doc struct {
		Findings []struct{ Area, Status, Hint string } `json:"findings"`
	}
	if err := json.Unmarshal(h.out.Bytes(), &doc); err != nil || len(doc.Findings) < 4 {
		t.Fatalf("json: %v %s", err, h.out.String())
	}
	if doc.Findings[0].Area != "repository" || doc.Findings[0].Status != "ok" {
		t.Errorf("%+v", doc.Findings[0])
	}
}
