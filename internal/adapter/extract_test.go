// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"math/rand"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/borgtest"
)

func TestExtractArgvAndStream(t *testing.T) {
	fe := &fakeExec{next: canned("hello", 0, "")}
	c := newTestClient(t, fe, nil)
	hostile := "docs/it's $HOME `id`\nx"
	rc, err := c.Extract(context.Background(), "snap `x`", "/"+hostile)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rc)
	if err != nil || string(b) != "hello" {
		t.Fatalf("%q %v", b, err)
	}
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("read after EOF: %v", err)
	}
	want := []string{"borg", "--log-json", "extract", "--lock-wait", "1", "--stdout", "--", "/repo::snap `x`", "pp:" + hostile}
	if strings.Join(fe.calls[0].Argv, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("argv %q", fe.calls[0].Argv)
	}
}

func TestExtractReportsBorgFailureAtEOF(t *testing.T) {
	stderr := `{"type":"log_message","levelname":"ERROR","message":"bad","msgid":"IntegrityError"}`
	c := newTestClient(t, &fakeExec{next: canned("partial", 2, stderr)}, nil)
	rc, err := c.Extract(context.Background(), "s", "a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(rc)
	if !errors.Is(err, KindCorruption) || string(b) != "partial" {
		t.Fatalf("truncated stream must surface corruption: %q %v", b, err)
	}
	if _, err := rc.Read(make([]byte, 1)); !errors.Is(err, KindCorruption) {
		t.Fatalf("sticky error lost: %v", err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("pipe broke") }

func TestExtractReadErrorAndEarlyClose(t *testing.T) {
	fe := &fakeExec{next: func(int, context.Context, Cmd) (Process, error) {
		return &fakeProc{out: errReader{}, exit: -1}, nil
	}}
	rc, _ := newTestClient(t, fe, nil).Extract(context.Background(), "s", "a")
	if _, err := rc.Read(make([]byte, 4)); err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("read error must not look like EOF: %v", err)
	}
	// Close before EOF stops the process and is idempotent.
	rc, _ = newTestClient(t, blockingExec(), nil).Extract(context.Background(), "s", "a")
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := rc.Read(make([]byte, 1)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("read after close: %v", err)
	}
}

func TestExtractValidationAndStartFailure(t *testing.T) {
	c := newTestClient(t, &fakeExec{next: canned("", 0, "")}, nil)
	for _, a := range [][2]string{{"", "p"}, {"a\x00", "p"}, {"a", ""}, {"a", "p\x00"}} {
		if _, err := c.Extract(context.Background(), a[0], a[1]); err == nil {
			t.Errorf("accepted %q", a)
		}
	}
	fe := &fakeExec{next: func(int, context.Context, Cmd) (Process, error) { return nil, errors.New("fork") }}
	if _, err := newTestClient(t, fe, nil).Extract(context.Background(), "s", "a"); err == nil {
		t.Error("start failure swallowed")
	}
}

func TestIntegrationExtractLargeFileStreamsAndHostileNames(t *testing.T) {
	t.Parallel()
	fx := borgtest.New(t)
	big := make([]byte, 16<<20)
	rand.New(rand.NewSource(7)).Read(big) // #nosec G404 -- deterministic test data
	fx.Archive("s", time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC), map[string]string{
		"big.bin": string(big), "we ird/it's $HOME `x`\nnl.txt": "tricky", "pat[a]*/q?.txt": "glob",
	})
	c := clientFor(t, fx, nil)
	rc, err := c.Extract(context.Background(), "s", "big.bin")
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	n, err := io.Copy(h, rc) // streamed in chunks, never held whole by the adapter
	want := sha256.Sum256(big)
	if err != nil || n != int64(len(big)) || string(h.Sum(nil)) != string(want[:]) {
		t.Fatalf("n=%d err=%v", n, err)
	}
	_ = rc.Close()
	for p, want := range map[string]string{"we ird/it's $HOME `x`\nnl.txt": "tricky", "pat[a]*/q?.txt": "glob"} {
		rc, err := c.Extract(context.Background(), "s", p)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		if err != nil || string(b) != want {
			t.Errorf("%q: %q %v", p, b, err)
		}
	}
	// Abandoning a stream early releases the repository lock.
	rc, err = c.Extract(context.Background(), "s", "big.bin")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadFull(rc, make([]byte, 1024))
	if err := rc.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ListArchives(context.Background()); err != nil {
		t.Fatalf("lock left behind after early close: %v", err)
	}
}
