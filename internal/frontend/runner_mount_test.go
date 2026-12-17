// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"strings"
	"testing"
)

// The job runner sees a borg mount through the same injectable mount table.
func TestRunnerUsesInjectedMountTable(t *testing.T) {
	t.Parallel()
	e := newJobEnv(t)
	e.h.app.MountInfo = func() string { return borgMountInfo }
	if code := e.h.run("run", "--job", "docs"); code != ExitOK && code != ExitPartial {
		t.Fatalf("%d %s", code, e.h.err.String())
	}
	if !strings.Contains(e.h.err.String(), "mnt") {
		t.Fatalf("the run did not report the injected mount: %s", e.h.err.String())
	}
}
