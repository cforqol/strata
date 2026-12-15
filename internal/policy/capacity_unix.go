// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build unix

package policy

import (
	"fmt"
	"syscall"
)

// LocalUsage reports the space of the filesystem holding path (a local
// repository). Remote repositories report nothing: the stage is then skipped
// and says so.
func LocalUsage(path string) (Usage, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return Usage{}, fmt.Errorf("statfs %s: %w", path, err)
	}
	bs := int64(st.Bsize)          // #nosec G115 -- block size is small and positive
	total := int64(st.Blocks) * bs // #nosec G115 -- filesystem sizes fit int64
	free := int64(st.Bavail) * bs  // #nosec G115 -- as above
	return Usage{Used: total - free, Total: total}, nil
}
