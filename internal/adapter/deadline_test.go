// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A deadline or cancel that fires before the process starts is a timeout or a
// cancellation, never "unknown".
func TestExpiredContextBeforeStart(t *testing.T) {
	failing := &fakeExec{next: func(_ int, ctx context.Context, _ Cmd) (Process, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	c := newTestClient(t, failing, func(cfg *Config) { cfg.OpTimeout = time.Millisecond })
	if _, err := c.ListArchives(context.Background()); !errors.Is(err, KindTimeout) {
		t.Fatalf("deadline: %v", err)
	}
	c = newTestClient(t, failing, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.ListArchives(ctx); !errors.Is(err, KindCanceled) {
		t.Fatalf("cancel: %v", err)
	}
}
