// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"io"
	"testing"
)

func TestPipeForDeliversTheSecret(t *testing.T) {
	r, err := pipeFor([]byte("s3cret"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	b, _ := io.ReadAll(r)
	if string(b) != "s3cret\n" {
		t.Fatalf("%q", b)
	}
}

func TestLiveLocksRemoteAndMalformed(t *testing.T) {
	remote := newTestClient(t, &fakeExec{next: canned("", 0, "")}, func(c *Config) { c.Repo = "ssh://u@h/./r" })
	if l, err := remote.LiveLocks(); l != nil || err != nil {
		t.Fatalf("%v %v", l, err)
	}
	bad := lockClient(t, repoWithRoster(t, `{`), nil, true)
	if _, err := bad.LiveLocks(); err == nil {
		t.Fatal("malformed roster must fail")
	}
	c := lockClient(t, repoWithRoster(t, `{"exclusive":[["box.lan@1",42,0],["other@1",43,0]]}`), nil, false)
	l, err := c.LiveLocks()
	if err != nil || len(l) != 1 || l[0].PID != 43 {
		t.Fatalf("a dead local owner is not live, a foreign one is: %v %v", l, err)
	}
}
