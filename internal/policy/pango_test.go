// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"context"
	"strings"
	"testing"
)

func TestDesktopNotificationIsMarkupSafe(t *testing.T) {
	var argv []string
	send := DesktopSender(func(_ context.Context, a []string) error { argv = a; return nil })
	if err := send(context.Background(), Notification{Title: "a<b>", Body: "x & <i>y</i>"}); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(argv[len(argv)-2:], "|")
	if strings.ContainsAny(strings.ReplaceAll(got, "&amp;", ""), "<>") || !strings.Contains(got, "&lt;i&gt;") {
		t.Fatalf("%q", got)
	}
}
