// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !unix

package policy

import "errors"

// LocalUsage is unavailable on this platform; the capacity stage is skipped.
func LocalUsage(string) (Usage, error) {
	return Usage{}, errors.New("capacity check is not supported on this platform")
}
