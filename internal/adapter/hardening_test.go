// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"context"
	"strings"
	"testing"
)

func TestBorgSafetySwitchesAreForcedOffUnlessConfigured(t *testing.T) {
	t.Setenv("BORG_RELOCATED_REPO_ACCESS_IS_OK", "yes")
	t.Setenv("BORG_UNKNOWN_UNENCRYPTED_REPO_ACCESS_IS_OK", "yes")
	env := newTestClient(t, &fakeExec{next: canned("", 0, "")}, nil).environ()
	if got := strings.Join(env, "\n"); strings.Contains(got, "ACCESS_IS_OK=yes") || strings.Count(got, "ACCESS_IS_OK=no") != 2 {
		t.Fatalf("%q", got)
	}
	env = newTestClient(t, &fakeExec{next: canned("", 0, "")}, func(c *Config) {
		c.Env = []string{"BORG_RELOCATED_REPO_ACCESS_IS_OK=yes"}
	}).environ()
	if env[len(env)-1] != "BORG_RELOCATED_REPO_ACCESS_IS_OK=yes" {
		t.Fatalf("the configuration must be able to override: %q", env)
	}
}

func TestPassphraseCommandOutputIsBounded(t *testing.T) {
	p := Passphrase{Command: []string{"sh", "-c", "yes aaaaaaaaaa | head -c 100000"}}
	if _, err := p.read(context.Background()); err == nil {
		t.Fatal("an oversized command output must fail")
	}
}

func TestForeignLockMessageNamesThisHost(t *testing.T) {
	c := lockClient(t, repoWithRoster(t, `{"exclusive":[["other.org@1",42,0]]}`), nil, false)
	_, err := c.ClearStaleLocks(context.Background())
	if err == nil || !strings.Contains(err.Error(), "box.lan") || !strings.Contains(err.Error(), "BORG_HOST_ID") {
		t.Fatalf("%v", err)
	}
}
