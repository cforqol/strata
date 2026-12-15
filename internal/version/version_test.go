// SPDX-License-Identifier: AGPL-3.0-or-later

package version

import (
	"regexp"
	"testing"
)

func TestVersionIsBareSemver(t *testing.T) {
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(Version()) {
		t.Fatalf("version %q is not bare X.Y.Z", Version())
	}
}
