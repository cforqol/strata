// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Event is what happened, which decides who hears of it and how often
// (plan 17).
type Event string

// Events. Success is silent by default.
const (
	EventSuccess       Event = "success"
	EventJobFailure    Event = "job-failure"
	EventUnreachable   Event = "unreachable"
	EventVerifyFailure Event = "verification-failure"
)

// Throttle intervals (plan 17). A job failure is reported once per run (the
// run is the unit, so no interval); a sleeping server must not produce a
// notification storm, hence several hours for unreachable.
var throttles = map[Event]time.Duration{
	EventUnreachable:   6 * time.Hour,
	EventVerifyFailure: 24 * time.Hour,
}

// Notification is one message.
type Notification struct {
	Event Event
	Title string
	Body  string
	At    time.Time
}

// Notifier fans a notification out to its channels. The journal always gets
// it; desktop and webhook only when configured, and only if the throttle for
// the event allows it. Every channel is injected.
type Notifier struct {
	// Journal records the message in the system journal (standard error of
	// the unit); it is never throttled and never fails.
	Journal func(Notification)
	// Desktop shows a desktop notification; nil when disabled.
	Desktop func(ctx context.Context, n Notification) error
	// Webhook posts the message; nil when disabled.
	Webhook func(ctx context.Context, n Notification) error
	State   StateStore
	Now     func() time.Time
	Log     *slog.Logger
}

// Result says what happened to one notification.
type Result struct {
	Journaled  bool
	Alerted    bool     // at least one optional channel delivered
	Throttled  bool     // the optional channels were suppressed by the throttle
	ChannelErr []string // bounded errors of optional channels (never the webhook address)
}

// Notify delivers n. Success events go nowhere. A failing optional channel
// never prevents the others and is reported in the result.
func (nt *Notifier) Notify(ctx context.Context, n Notification) Result {
	var res Result
	if n.Event == EventSuccess {
		return res
	}
	if n.At.IsZero() {
		n.At = nt.now()
	}
	if nt.Journal != nil {
		nt.Journal(n)
		res.Journaled = true
	}
	if nt.Desktop == nil && nt.Webhook == nil {
		return res
	}
	st, _ := nt.State.Load()
	if iv, ok := throttles[n.Event]; ok {
		if last, seen := st.Notified[string(n.Event)]; seen && n.At.Sub(last) >= 0 && n.At.Sub(last) < iv {
			res.Throttled = true
			return res
		}
	}
	for name, send := range map[string]func(context.Context, Notification) error{"desktop": nt.Desktop, "webhook": nt.Webhook} {
		if send == nil {
			continue
		}
		if err := send(ctx, n); err != nil {
			res.ChannelErr = append(res.ChannelErr, name+": "+Excerpt(err.Error()))
			continue
		}
		res.Alerted = true
	}
	if res.Alerted {
		at := n.At.UTC()
		if err := nt.State.Update(func(s *State) {
			if s.Notified == nil {
				s.Notified = map[string]time.Time{}
			}
			s.Notified[string(n.Event)] = at
		}); err != nil && nt.Log != nil {
			nt.Log.Warn("could not record the notification time", "err", err)
		}
	}
	return res
}

func (nt *Notifier) now() time.Time {
	if nt.Now != nil {
		return nt.Now()
	}
	return time.Now()
}

// FromReport turns a finished run into the notifications it deserves: one for
// the unreachable destination, one for all failed jobs (once per run), one for
// a failed verification. A clean run produces none.
func FromReport(rep Report, at time.Time) []Notification {
	var out []Notification
	if rep.Busy {
		return nil
	}
	if errors.Is(rep.Fatal, ErrUnreachable) {
		return []Notification{{Event: EventUnreachable, At: at, Title: "strata: backup destination unreachable",
			Body: Excerpt(rep.Fatal.Error())}}
	}
	var failed []string
	for _, j := range rep.Jobs {
		if j.Result == ResultFailed {
			why := ""
			if j.Err != nil {
				why = ": " + Excerpt(j.Err.Error())
			}
			failed = append(failed, j.Job+why)
		}
	}
	if rep.Fatal != nil && len(failed) == 0 {
		failed = append(failed, Excerpt(rep.Fatal.Error()))
	}
	if len(failed) > 0 {
		out = append(out, Notification{Event: EventJobFailure, At: at, Title: fmt.Sprintf("strata: %d backup failure(s)", len(failed)),
			Body: Excerpt(strings.Join(failed, "; "))})
	}
	for _, s := range rep.Stages {
		if s.Stage == StageVerify && s.Status == StageFailed {
			out = append(out, Notification{Event: EventVerifyFailure, At: at, Title: "strata: repository verification failed",
				Body: Excerpt(s.Detail)})
		}
	}
	return out
}

// ValidateWebhook accepts https addresses, and http only for loopback hosts
// (local receivers and tests). The address may carry a secret token, so it is
// never printed or logged by this package.
func ValidateWebhook(raw string) error {
	if raw == "" || len(raw) > 2000 || strings.ContainsAny(raw, "\x00\r\n \t") {
		return errors.New("webhook must be a single URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return errors.New("webhook must be a valid URL")
	}
	switch u.Scheme {
	case "https":
	case "http":
		h := u.Hostname()
		if h != "localhost" && h != "127.0.0.1" && h != "::1" {
			return errors.New("webhook must use https (plain http is allowed only for localhost)")
		}
	default:
		return errors.New("webhook must use https")
	}
	return nil
}

// WebhookSender returns the webhook channel. Requests time out, redirects are
// not followed (a token must not travel to a third party), the response is
// read only as far as needed, and errors never contain the address.
func WebhookSender(raw string, host func() string, client *http.Client) (func(context.Context, Notification) error, error) {
	if err := ValidateWebhook(raw); err != nil {
		return nil, err
	}
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return func(ctx context.Context, n Notification) error {
		body, err := json.Marshal(map[string]string{"event": string(n.Event), "title": n.Title, "body": n.Body,
			"host": host(), "time": n.At.UTC().Format(time.RFC3339), "source": "strata"})
		if err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, raw, bytes.NewReader(body))
		if err != nil {
			return errors.New("invalid webhook request")
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "strata")
		resp, err := c.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err // drops the URL (and any token in it)
			}
			return fmt.Errorf("webhook request failed: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return fmt.Errorf("webhook answered HTTP %d", resp.StatusCode)
		}
		return nil
	}, nil
}

// DesktopSender returns the desktop channel using notify-send; run executes
// the argument list (no shell). Verification failures are critical.
func DesktopSender(run func(ctx context.Context, argv []string) error) func(context.Context, Notification) error {
	return func(ctx context.Context, n Notification) error {
		urgency := "normal"
		if n.Event == EventVerifyFailure {
			urgency = "critical"
		}
		return run(ctx, []string{"notify-send", "--app-name=strata", "--urgency=" + urgency, "--", pangoEscape(n.Title), pangoEscape(n.Body)})
	}
}

// pangoEscape stops notification servers that render markup from interpreting
// file names inside the text.
func pangoEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// JournalWriter returns the journal channel: one structured line per message
// on w (a unit's standard error is the journal). Only the message, never
// paths of the user's files beyond what the bounded excerpt already holds.
func JournalWriter(w io.Writer) func(Notification) {
	if w == nil {
		w = os.Stderr
	}
	return func(n Notification) {
		_, _ = fmt.Fprintf(w, "strata notify event=%s title=%q body=%q\n", n.Event, n.Title, n.Body)
	}
}
