// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/adapter"
)

type sink struct {
	journal []Notification
	desktop []Notification
	webhook []Notification
}

func (s *sink) notifier(t *testing.T, now *time.Time) *Notifier {
	t.Helper()
	return &Notifier{
		Journal: func(n Notification) { s.journal = append(s.journal, n) },
		Desktop: func(_ context.Context, n Notification) error { s.desktop = append(s.desktop, n); return nil },
		Webhook: func(_ context.Context, n Notification) error { s.webhook = append(s.webhook, n); return nil },
		State:   StateStore{Path: filepath.Join(t.TempDir(), "state.json")},
		Now:     func() time.Time { return *now },
	}
}

func TestNotifyChannelsAndSilentSuccess(t *testing.T) {
	now := t0
	var s sink
	n := s.notifier(t, &now)
	if r := n.Notify(context.Background(), Notification{Event: EventSuccess, Title: "ok"}); r.Journaled || r.Alerted || len(s.journal) != 0 {
		t.Fatalf("success must be silent by default: %+v", r)
	}
	r := n.Notify(context.Background(), Notification{Event: EventJobFailure, Title: "failed", Body: "home: boom"})
	if !r.Journaled || !r.Alerted || len(s.journal) != 1 || len(s.desktop) != 1 || len(s.webhook) != 1 {
		t.Fatalf("job failure goes to every channel: %+v %+v", r, s)
	}
	// Job failures are once per run, not throttled by time: the next run reports again.
	r = n.Notify(context.Background(), Notification{Event: EventJobFailure, Title: "failed again"})
	if r.Throttled || len(s.webhook) != 2 {
		t.Fatalf("job failures are not time-throttled: %+v", r)
	}
	// Only the journal when nothing optional is configured.
	bare := &Notifier{Journal: func(Notification) {}, State: n.State, Now: n.Now}
	if r := bare.Notify(context.Background(), Notification{Event: EventJobFailure}); !r.Journaled || r.Alerted || r.Throttled {
		t.Fatalf("journal only: %+v", r)
	}
}

func TestNotifyThrottles(t *testing.T) {
	now := t0
	var s sink
	n := s.notifier(t, &now)
	send := func(e Event) Result { return n.Notify(context.Background(), Notification{Event: e, Title: string(e)}) }

	// Unreachable: once per several hours; the journal still records every occurrence.
	if r := send(EventUnreachable); !r.Alerted {
		t.Fatal("first unreachable alerts")
	}
	for i := 0; i < 5; i++ {
		now = now.Add(time.Hour)
		if r := send(EventUnreachable); !r.Throttled || r.Alerted || !r.Journaled {
			t.Fatalf("hour %d: a sleeping server must not cause a storm: %+v", i+1, r)
		}
	}
	if len(s.webhook) != 1 || len(s.journal) != 6 {
		t.Fatalf("webhook %d journal %d", len(s.webhook), len(s.journal))
	}
	now = now.Add(time.Hour + time.Minute) // 6h01 after the first
	if r := send(EventUnreachable); !r.Alerted {
		t.Fatalf("after the interval it alerts again: %+v", r)
	}

	// Verification failure: once per day, independent of the unreachable throttle.
	if r := send(EventVerifyFailure); !r.Alerted {
		t.Fatal("first verification failure alerts")
	}
	now = now.Add(23 * time.Hour)
	if r := send(EventVerifyFailure); !r.Throttled {
		t.Fatal("within a day")
	}
	now = now.Add(2 * time.Hour)
	if r := send(EventVerifyFailure); !r.Alerted {
		t.Fatal("after a day")
	}
	// The throttle survives a new process: it lives in the state file.
	n2 := &Notifier{Webhook: n.Webhook, State: n.State, Now: n.Now}
	if r := n2.Notify(context.Background(), Notification{Event: EventVerifyFailure}); !r.Throttled {
		t.Fatalf("throttle must persist: %+v", r)
	}
}

func TestNotifyChannelFailuresAreReportedNotFatal(t *testing.T) {
	now := t0
	var s sink
	n := s.notifier(t, &now)
	n.Webhook = func(context.Context, Notification) error {
		return errors.New("connection refused\nsecret-token-in-address")
	}
	r := n.Notify(context.Background(), Notification{Event: EventJobFailure, Title: "x"})
	if !r.Alerted || len(s.desktop) != 1 || len(r.ChannelErr) != 1 || strings.Contains(r.ChannelErr[0], "\n") || !strings.HasPrefix(r.ChannelErr[0], "webhook:") {
		t.Fatalf("one failing channel must not stop the others: %+v", r)
	}
	// If every optional channel fails, the throttle is not consumed: try again next time.
	n.Desktop = func(context.Context, Notification) error { return errors.New("no display") }
	if r := n.Notify(context.Background(), Notification{Event: EventUnreachable}); r.Alerted || len(r.ChannelErr) != 2 {
		t.Fatalf("%+v", r)
	}
	n.Desktop = func(_ context.Context, nn Notification) error { s.desktop = append(s.desktop, nn); return nil }
	if r := n.Notify(context.Background(), Notification{Event: EventUnreachable}); !r.Alerted || r.Throttled {
		t.Fatalf("a failed delivery must not start the throttle: %+v", r)
	}
}

func TestFromReport(t *testing.T) {
	if got := FromReport(Report{Busy: true}, t0); got != nil {
		t.Errorf("busy: %v", got)
	}
	if got := FromReport(Report{Jobs: []JobResult{{Job: "a", Result: ResultOK}}}, t0); len(got) != 0 {
		t.Errorf("a clean run is silent: %v", got)
	}
	got := FromReport(Report{Fatal: errors.New("x: " + ErrUnreachable.Error()), Exit: ExitUnreachable}, t0)
	if len(got) != 1 || got[0].Event != EventJobFailure {
		t.Errorf("a plain error is not 'unreachable'; it is a run failure: %v", got)
	}
	unr := FromReport(Report{Fatal: wrapUnreachable(), Exit: ExitUnreachable}, t0)
	if len(unr) != 1 || unr[0].Event != EventUnreachable || !strings.Contains(unr[0].Body, "no answer") {
		t.Errorf("unreachable: %+v", unr)
	}
	jobs := FromReport(Report{Jobs: []JobResult{
		{Job: "a", Result: ResultFailed, Err: errors.New("disk\nfull")}, {Job: "b", Result: ResultOK}, {Job: "c", Result: ResultFailed, Err: &adapter.Error{Kind: adapter.KindAuth, Op: "create", Msg: "wrong passphrase"}},
	}}, t0)
	if len(jobs) != 1 || jobs[0].Event != EventJobFailure || !strings.Contains(jobs[0].Title, "2 backup") || strings.Contains(jobs[0].Body, "\n") ||
		!strings.Contains(jobs[0].Body, "a: disk full") || !strings.Contains(jobs[0].Body, "c: borg create: auth") {
		t.Errorf("one notification per run: %+v", jobs)
	}
	fatal := FromReport(Report{Fatal: errors.New("destination is 97% full"), Exit: ExitRepo}, t0)
	if len(fatal) != 1 || fatal[0].Event != EventJobFailure || !strings.Contains(fatal[0].Body, "97%") {
		t.Errorf("a run-level failure is reported: %+v", fatal)
	}
	ver := FromReport(Report{Stages: []StageResult{{Stage: StageVerify, Status: StageFailed, Detail: "segment missing"}}, Exit: ExitRepo}, t0)
	if len(ver) != 1 || ver[0].Event != EventVerifyFailure || ver[0].Body != "segment missing" {
		t.Errorf("verification: %+v", ver)
	}
}

func wrapUnreachable() error {
	return errors.Join(ErrUnreachable, errors.New("no answer after 3m0s"))
}

func TestWebhookValidation(t *testing.T) {
	for _, ok := range []string{"https://hooks.example.org/x/TOKEN", "http://localhost:8080/h", "http://127.0.0.1/h", "http://[::1]:9/h"} {
		if err := ValidateWebhook(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "ftp://x/y", "http://example.org/h", "https://", "not a url", "https://x/y\nHost: z", "javascript:alert(1)", "https://x/" + strings.Repeat("a", 2100)} {
		if err := ValidateWebhook(bad); err == nil {
			t.Errorf("%q accepted", bad)
		} else if strings.Contains(err.Error(), "example.org/h") {
			t.Errorf("the address must not appear in errors: %v", err)
		}
	}
}

func TestWebhookSenderPostsJSONAndHidesTheAddress(t *testing.T) {
	var got map[string]string
	var ctype, ua string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctype, ua = r.Header.Get("Content-Type"), r.Header.Get("User-Agent")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	send, err := WebhookSender(srv.URL+"/hook/SECRET", func() string { return "laptop" }, nil)
	if err != nil {
		t.Fatal(err)
	}
	n := Notification{Event: EventVerifyFailure, Title: "t", Body: "b", At: t0}
	if err := send(context.Background(), n); err != nil {
		t.Fatal(err)
	}
	if got["event"] != "verification-failure" || got["title"] != "t" || got["host"] != "laptop" || got["source"] != "strata" || got["time"] != "2024-11-22T12:00:00Z" || ctype != "application/json" || ua != "strata" {
		t.Fatalf("payload %v %s %s", got, ctype, ua)
	}
	if _, err := WebhookSender("http://example.org/h", func() string { return "" }, nil); err == nil {
		t.Error("remote plain http accepted")
	}

	// Errors never carry the address (it may hold a token).
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) }))
	send, _ = WebhookSender(bad.URL+"/hook/SECRET", func() string { return "h" }, nil)
	err = send(context.Background(), n)
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") || strings.Contains(err.Error(), "SECRET") {
		t.Fatalf("status error: %v", err)
	}
	bad.Close()
	err = send(context.Background(), n)
	if err == nil || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "127.0.0.1") && strings.Contains(err.Error(), "/hook") {
		t.Fatalf("transport error must not echo the URL: %v", err)
	}

	// Redirects are not followed: a token must not travel to another host.
	hits := 0
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer target.Close()
	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer redir.Close()
	send, _ = WebhookSender(redir.URL+"/h", func() string { return "h" }, nil)
	if err := send(context.Background(), n); err == nil || hits != 0 {
		t.Fatalf("redirect: %v hits=%d", err, hits)
	}
}

func TestDesktopAndJournalSenders(t *testing.T) {
	var argv []string
	d := DesktopSender(func(_ context.Context, a []string) error { argv = a; return nil })
	_ = d(context.Background(), Notification{Event: EventVerifyFailure, Title: "-evil title", Body: "b"})
	if strings.Join(argv, "|") != "notify-send|--app-name=strata|--urgency=critical|--|-evil title|b" {
		t.Errorf("argv %q", argv)
	}
	_ = d(context.Background(), Notification{Event: EventJobFailure, Title: "t", Body: "b"})
	if argv[2] != "--urgency=normal" {
		t.Errorf("urgency %q", argv)
	}
	var buf bytes.Buffer
	JournalWriter(&buf)(Notification{Event: EventJobFailure, Title: "a\nb", Body: "x"})
	if strings.Count(buf.String(), "\n") != 1 || !strings.Contains(buf.String(), `event=job-failure`) {
		t.Errorf("journal line must be one line: %q", buf.String())
	}
}
