// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"reflect"
	"testing"
)

func TestBorgMountsReadsMountinfo(t *testing.T) {
	info := "36 25 0:30 / /mnt/my\\040backups rw,nosuid - fuse.borgfs borgfs rw\n37 25 0:31 / / rw - ext4 /dev/sda1 rw\n"
	if m := BorgMounts(info); !reflect.DeepEqual(m, []string{"/mnt/my backups"}) {
		t.Fatalf("%v", m)
	}
}
