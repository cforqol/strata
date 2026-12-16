// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import "testing"

func TestAppendOnlyAndStorageAdmin(t *testing.T) {
	env := testEnv(t)
	for _, tc := range []struct {
		dest string
		want bool
	}{
		{"host = \"h\"\nuser = \"u\"\nrepo_path = \"r\"\n", true},
		{"host = \"h\"\nuser = \"u\"\nrepo_path = \"r\"\nappend_only = false\n", false},
		{"repo_path = \"/r\"\n", false},
		{"repo_path = \"/r\"\nappend_only = true\n", true},
	} {
		c, err := Parse([]byte("[destination]\n"+tc.dest), "c.toml", env)
		if err != nil || c.Destination.AppendOnly != tc.want {
			t.Errorf("%q: %v %v", tc.dest, c, err)
		}
	}
	c, err := Parse([]byte("[destination]\nrepo_path = \"/r\"\nstorage_admin = \"root@nas.lan\"\n"), "c.toml", env)
	if err != nil || c.Destination.StorageAdmin != "root@nas.lan" {
		t.Fatalf("%v %v", c, err)
	}
	for _, bad := range []string{"nas", "-x@h", "a b@h", "a@", "a@h;x"} {
		if _, err := Parse([]byte("[destination]\nrepo_path = \"/r\"\nstorage_admin = \""+bad+"\"\n"), "c.toml", env); err == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
	if _, err := Parse([]byte("[destination]\nrepo_path = \"/r\"\nappend_only = \"yes\"\n"), "c.toml", env); err == nil {
		t.Error("append_only must be a boolean")
	}
}
