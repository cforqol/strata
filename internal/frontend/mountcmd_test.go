// SPDX-License-Identifier: AGPL-3.0-or-later

package frontend

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cforqol/strata/internal/core"
)

type mountBackend struct {
	*fakeBackend
	mounted, unmounted [2]string
	err                error
}

func (m *mountBackend) Mount(_ context.Context, archive, mp string) error {
	m.mounted = [2]string{archive, mp}
	return m.err
}

func (m *mountBackend) Unmount(_ context.Context, mp string) error {
	m.unmounted[0] = mp
	return m.err
}

func mountHarness(t *testing.T) (*harness, *mountBackend) {
	t.Helper()
	h := newHarness(map[string]string{"STRATA_REPO": "r"})
	mb := &mountBackend{fakeBackend: h.be}
	mb.snaps = []core.Snapshot{{Name: "old", Time: epoch.Add(-48 * time.Hour)}, {Name: "new", Time: epoch.Add(-time.Hour)}}
	h.app.Open = func(Settings, *slog.Logger) (Backend, error) { return mb, nil }
	return h, mb
}

func TestMountAndUnmountCommands(t *testing.T) {
	h, mb := mountHarness(t)
	dir := t.TempDir()
	if code := h.run("mount", dir); code != ExitOK || mb.mounted != [2]string{"new", dir} || !strings.Contains(h.out.String(), "Mounted snapshot new read-only") {
		t.Fatalf("%d %v %s %s", code, mb.mounted, h.out.String(), h.err.String())
	}
	h.out.Reset()
	if code := h.run("mount", "-s", "old", dir); code != ExitOK || mb.mounted[0] != "old" {
		t.Fatalf("%d %v", code, mb.mounted)
	}
	if code := h.run("mount", "--all", dir); code != ExitOK || mb.mounted[0] != "" || !strings.Contains(h.out.String(), "every snapshot") {
		t.Fatalf("%d %v", code, mb.mounted)
	}
	h.out.Reset()
	if code := h.run("--json", "mount", dir); code != ExitOK || !strings.Contains(h.out.String(), `"command": "mount"`) {
		t.Fatalf("%d %s", code, h.out.String())
	}
	h.out.Reset()
	if code := h.run("unmount", dir); code != ExitOK || mb.unmounted[0] != dir || !strings.Contains(h.out.String(), "Unmounted") {
		t.Fatalf("%d %v %s", code, mb.unmounted, h.out.String())
	}
	h.out.Reset()
	if code := h.run("--json", "umount", dir); code != ExitOK || !strings.Contains(h.out.String(), `"command": "unmount"`) {
		t.Fatalf("%d %s", code, h.out.String())
	}
}

func TestMountRefusals(t *testing.T) {
	h, mb := mountHarness(t)
	dir := t.TempDir()
	full := t.TempDir()
	if err := os.WriteFile(filepath.Join(full, "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(full, "f")
	for name, args := range map[string][]string{
		"no mount point":     {"mount"},
		"all and selector":   {"mount", "--all", "-s", "old", dir},
		"missing folder":     {"mount", filepath.Join(dir, "nope")},
		"not a folder":       {"mount", file},
		"not empty":          {"mount", full},
		"bad selector":       {"mount", "-s", "@nonsense!", dir},
		"unmount no arg":     {"unmount"},
		"unmount two args":   {"unmount", dir, dir},
		"extra flag":         {"mount", "--bogus", dir},
		"unknown snapshot x": {"mount", "-s", "ghost", dir},
	} {
		h.err.Reset()
		if code := h.run(args...); code == ExitOK {
			t.Errorf("%s must fail", name)
		}
	}
	if mb.mounted != ([2]string{}) {
		t.Errorf("a refusal must not mount: %v", mb.mounted)
	}
	mb.err = errors.New("fuse: device not found")
	if code := h.run("mount", dir); code == ExitOK {
		t.Error("an engine failure must surface")
	}
	if code := h.run("unmount", dir); code == ExitOK {
		t.Error("an engine failure must surface")
	}
	// A backend that cannot mount.
	h2 := newHarness(map[string]string{"STRATA_REPO": "r"})
	if code := h2.run("mount", dir); code != ExitConfig || !strings.Contains(h2.err.String(), "cannot mount") {
		t.Errorf("%d %s", code, h2.err.String())
	}
	if code := h2.run("unmount", dir); code != ExitConfig {
		t.Errorf("%d", code)
	}
}

const borgMountInfo = "36 25 0:30 / /mnt/b rw,nosuid - fuse.borgfs borgfs rw,user_id=0\n"

func TestActiveMountWarning(t *testing.T) {
	t.Parallel()
	e := newJobEnv(t)
	e.h.app.MountInfo = func() string { return borgMountInfo }
	if code := e.h.run("run", "--job", "docs"); code != ExitOK && code != ExitPartial {
		t.Fatalf("run: %d %s", code, e.h.err.String())
	}
	if !strings.Contains(e.h.err.String(), "warning: a borg mount is active at /mnt/b") {
		t.Fatalf("no warning: %s", e.h.err.String())
	}
	e.h.err.Reset()
	if code := e.h.run("--json", "run", "--job", "docs"); code != ExitOK && code != ExitPartial {
		t.Fatalf("json run: %d", code)
	}
	if strings.Contains(e.h.err.String(), "warning") {
		t.Fatalf("--json must not print the warning: %s", e.h.err.String())
	}
	e.h.app.MountInfo = func() string { return "36 25 0:30 / / rw - ext4 /dev/sda1 rw\n" }
	if w := e.h.app.activeMountWarning(); w != "" {
		t.Fatalf("no mount, no warning: %s", w)
	}
}

func TestOpenRefusesAHostileTemporaryFolder(t *testing.T) {
	for name, setup := range map[string]func(base, victim string){
		"symlink":      func(base, victim string) { _ = os.Symlink(victim, base) },
		"open to all":  func(base, _ string) { _ = os.Mkdir(base, 0o755) },
		"not a folder": func(base, _ string) { _ = os.WriteFile(base, nil, 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			h, _ := memHarness(t)
			h.app.Opener = func(context.Context, string) error { t.Error("must not open"); return nil }
			tmp, victim := t.TempDir(), t.TempDir()
			old := filepath.Join(victim, "copy-precious")
			if err := os.Mkdir(old, 0o700); err != nil {
				t.Fatal(err)
			}
			past := h.app.Now().Add(-72 * time.Hour)
			_ = os.Chtimes(old, past, past)
			h.app.TempDir = func() string { return tmp }
			setup(filepath.Join(tmp, "strata-open-"+strconv.Itoa(os.Getuid())), victim)
			if code := h.run("open", "docs/keep.txt"); code == ExitOK || !strings.Contains(h.err.String(), "private folder") {
				t.Fatalf("%d %s", code, h.err.String())
			}
			if !exists(old) {
				t.Fatal("a refused open must delete nothing")
			}
		})
	}
}
