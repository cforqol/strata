// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"strings"
	"testing"
)

func TestCheckWebhook(t *testing.T) {
	for _, ok := range []string{"https://hooks.example.com/x?token=1", "http://localhost:8080/h", "http://127.0.0.1/h", "http://[::1]/h"} {
		if err := checkWebhook(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for name, bad := range map[string]string{
		"empty": "", "plain http remote": "http://example.com/h", "ftp": "ftp://example.com/x", "no host": "https:///x",
		"space": "https://a.com/a b", "newline": "https://a.com/\nx", "too long": "https://a.com/" + strings.Repeat("a", 2100),
		"not a url": "://", "scheme only": "https:",
	} {
		if err := checkWebhook(bad); err == nil {
			t.Errorf("%s: %q accepted", name, bad)
		}
	}
}
