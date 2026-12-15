// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2024, 11, 22, 12, 0, 0, 0, time.UTC)

func TestParseRetention(t *testing.T) {
	r, err := ParseRetention("  weekly=4 daily=7   monthly=6 ")
	if err != nil || r != (Retention{Daily: 7, Weekly: 4, Monthly: 6}) {
		t.Fatalf("%+v %v", r, err)
	}
	if r.String() != "daily=7 weekly=4 monthly=6" {
		t.Errorf("canonical form: %s", r.String())
	}
	o := r.PruneOptions("job-")
	if o.Prefix != "job-" || o.Daily != 7 || o.Weekly != 4 || o.Monthly != 6 || o.Hourly != 0 || o.Yearly != 0 {
		t.Errorf("prune options %+v", o)
	}
	all, _ := ParseRetention("hourly=1 daily=2 weekly=3 monthly=4 yearly=5")
	if all.String() != "hourly=1 daily=2 weekly=3 monthly=4 yearly=5" {
		t.Errorf("all units: %s", all)
	}
	for _, bad := range []string{"", "   ", "daily", "daily=", "daily=0", "daily=-1", "daily=x", "daily=7 daily=8", "fortnightly=2", "daily=100001", "daily = 7", "7"} {
		if _, err := ParseRetention(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if d, err := ParseRetention(DefaultRetention); err != nil || d.Daily != 7 {
		t.Errorf("the default must parse: %v", err)
	}
}

func TestJobDefaultsAndOptions(t *testing.T) {
	j := Job{Name: "home", Paths: []string{"/home/u"}, Exclude: []string{"*/.cache", "*.tmp"}}.WithDefaults()
	if j.Retention != DefaultRetention || j.Compression != DefaultCompression {
		t.Errorf("defaults: %+v", j)
	}
	count := 0
	for _, e := range j.Exclude {
		if e == "*/.cache" {
			count++
		}
	}
	if count != 1 || !contains(j.Exclude, "*.tmp") || !contains(j.Exclude, "*/node_modules/.cache") {
		t.Errorf("excludes must be the defaults once plus the job's: %v", j.Exclude)
	}
	o := j.CreateOptions()
	if !o.OneFileSystem || o.Compression != "zstd,3" || !reflect.DeepEqual(o.ExcludeIfPresent, []string{".nobackup"}) {
		t.Errorf("options %+v", o)
	}
	cross := Job{Name: "a", Paths: []string{"/"}, CrossFileSystems: true}
	if cross.CreateOptions().OneFileSystem {
		t.Error("opt-out of single filesystem ignored")
	}
	if got := j.SnapshotName(t0); got != "home-20241122T120000Z" || j.Prefix() != "home-" {
		t.Errorf("name %q", got)
	}
	// Names carry the prefix that scopes retention.
	if !strings.HasPrefix(j.SnapshotName(t0), j.Prefix()) {
		t.Error("prefix mismatch")
	}
}

func contains(s []string, x string) bool {
	for _, v := range s {
		if v == x {
			return true
		}
	}
	return false
}

func TestJobValidateAndSelect(t *testing.T) {
	ok := Job{Name: "home", Paths: []string{"/h"}, Retention: "daily=3"}
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, j := range map[string]Job{
		"bad name": {Name: "Home", Paths: []string{"/h"}}, "no paths": {Name: "a"},
		"bad retention": {Name: "a", Paths: []string{"/h"}, Retention: "often"},
		"shell hook":    {Name: "a", Paths: []string{"/h"}, PreHook: []string{}},
		"empty arg0":    {Name: "a", Paths: []string{"/h"}, PostHook: []string{""}},
	} {
		if j.Validate() == nil {
			t.Errorf("%s accepted", name)
		}
	}
	all := []Job{{Name: "a"}, {Name: "b"}, {Name: "c"}}
	if got, err := SelectJobs(all, nil); err != nil || len(got) != 3 {
		t.Fatalf("all: %v %v", got, err)
	}
	if got, err := SelectJobs(all, []string{"c", "a"}); err != nil || got[0].Name != "c" || got[1].Name != "a" {
		t.Fatalf("named: %v %v", got, err)
	}
	if _, err := SelectJobs(all, []string{"zzz"}); err == nil || !strings.Contains(err.Error(), "a, b, c") {
		t.Fatalf("unknown: %v", err)
	}
	if _, err := SelectJobs(nil, nil); !errors.Is(err, ErrNoJobs) {
		t.Fatalf("none: %v", err)
	}
}

// fakeClock drives Availability without sleeping.
type fakeClock struct{ now time.Time }

func (c *fakeClock) Now() time.Time { return c.now }
func (c *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	c.now = c.now.Add(d)
	return nil
}

func TestAvailabilityStates(t *testing.T) {
	ctx := context.Background()
	mk := func(upAfter time.Duration, wake func(context.Context) error) (*Availability, *fakeClock, *[]time.Duration, *int) {
		clk := &fakeClock{now: t0}
		var progress []time.Duration
		probes := 0
		a := &Availability{
			Probe: func(context.Context) error {
				probes++
				if clk.now.Sub(t0) >= upAfter {
					return nil
				}
				return errors.New("no route to host")
			},
			Wake: wake, Sleep: clk.Sleep, Now: clk.Now, Interval: 5 * time.Second, Timeout: 60 * time.Second,
			Progress: func(d time.Duration) { progress = append(progress, d) },
		}
		return a, clk, &progress, &probes
	}
	// Already up: one probe, no wake.
	woke := 0
	a, _, _, probes := mk(0, func(context.Context) error { woke++; return nil })
	if err := a.Ensure(ctx); err != nil || woke != 0 || *probes != 1 {
		t.Fatalf("up: %v woke=%d probes=%d", err, woke, *probes)
	}
	// Asleep: wake once, poll with progress, then proceed.
	a, _, progress, _ := mk(20*time.Second, func(context.Context) error { woke++; return nil })
	if err := a.Ensure(ctx); err != nil || woke != 1 {
		t.Fatalf("wake: %v woke=%d", err, woke)
	}
	if !reflect.DeepEqual(*progress, []time.Duration{5 * time.Second, 10 * time.Second, 15 * time.Second, 20 * time.Second}) {
		t.Errorf("elapsed wait must be reported: %v", *progress)
	}
	// Never wakes: distinct, actionable message including the relay hint.
	a, clk, _, _ := mk(time.Hour, func(context.Context) error { return nil })
	err := a.Ensure(ctx)
	if !errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), "wake_relay") || clk.now.Sub(t0) < 60*time.Second {
		t.Fatalf("timeout: %v after %v", err, clk.now.Sub(t0))
	}
	a.RelayConfigured = true
	a.Probe = func(context.Context) error { return errors.New("down") }
	if err := a.Ensure(ctx); strings.Contains(err.Error(), "wake_relay") {
		t.Errorf("relay hint shown although a relay is configured: %v", err)
	}
	// No hardware address: cannot wake, says so.
	a, _, _, _ = mk(time.Hour, nil)
	if err := a.Ensure(ctx); !errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), "hardware address") {
		t.Fatalf("no wake: %v", err)
	}
	// Wake failure is reported with the original problem.
	a, _, _, _ = mk(time.Hour, func(context.Context) error { return errors.New("network is down") })
	if err := a.Ensure(ctx); !errors.Is(err, ErrUnreachable) || !strings.Contains(err.Error(), "network is down") {
		t.Fatalf("wake error: %v", err)
	}
	// Cancellation while polling.
	a, _, _, _ = mk(time.Hour, func(context.Context) error { return nil })
	a.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
	if err := a.Ensure(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestMagicPacketAndBroadcast(t *testing.T) {
	p, err := MagicPacket("AA:bb:cc:dd:ee:01")
	if err != nil || len(p) != 102 || !bytes.Equal(p[:6], bytes.Repeat([]byte{0xff}, 6)) || !bytes.Equal(p[96:], []byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0x01}) {
		t.Fatalf("packet %x %v", p, err)
	}
	for _, bad := range []string{"", "aa:bb", "zz:bb:cc:dd:ee:ff", "aa:bb:cc:dd:ee:ff:00:11"} {
		if _, err := MagicPacket(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	b, err := SubnetBroadcast(net.ParseIP("192.168.1.37"), net.CIDRMask(24, 32))
	if err != nil || b.String() != "192.168.1.255" {
		t.Fatalf("broadcast %v %v", b, err)
	}
	if b, _ := SubnetBroadcast(net.ParseIP("10.1.2.3"), net.CIDRMask(20, 32)); b.String() != "10.1.15.255" {
		t.Errorf("/20: %v", b)
	}
	if _, err := SubnetBroadcast(net.ParseIP("::1"), net.CIDRMask(64, 128)); err == nil {
		t.Error("ipv6 accepted")
	}
	if GlobalBroadcast.String() != "255.255.255.255" {
		t.Error("global broadcast")
	}
}

func TestNewWake(t *testing.T) {
	ctx := context.Background()
	if w, err := NewWake(WakeConfig{}, nil, nil); w != nil || err != nil {
		t.Fatal("no hardware address means no wake")
	}
	if _, err := NewWake(WakeConfig{HardwareAddr: "nope"}, nil, nil); err == nil {
		t.Fatal("bad mac accepted")
	}
	var gotAddr string
	var gotLen int
	send := func(_ context.Context, bc string, p []byte) error { gotAddr, gotLen = bc, len(p); return nil }
	w, _ := NewWake(WakeConfig{HardwareAddr: "aa:bb:cc:dd:ee:ff", Broadcast: "192.168.1.255"}, send, nil)
	if err := w(ctx); err != nil || gotAddr != "192.168.1.255" || gotLen != 102 {
		t.Fatalf("direct: %v %s %d", err, gotAddr, gotLen)
	}
	w, _ = NewWake(WakeConfig{HardwareAddr: "aa:bb:cc:dd:ee:ff"}, send, nil)
	_ = w(ctx)
	if gotAddr != "255.255.255.255" {
		t.Errorf("fallback to the global broadcast, got %s", gotAddr)
	}
	var relayArgs []string
	relay := func(_ context.Context, host, mac, bc string) error { relayArgs = []string{host, mac, bc}; return nil }
	w, _ = NewWake(WakeConfig{HardwareAddr: "aa:bb:cc:dd:ee:ff", Broadcast: "10.0.0.255", Relay: "pi.lan"}, send, relay)
	gotAddr = ""
	if err := w(ctx); err != nil || gotAddr != "" || !reflect.DeepEqual(relayArgs, []string{"pi.lan", "aa:bb:cc:dd:ee:ff", "10.0.0.255"}) {
		t.Fatalf("relay: %v %v %q", err, relayArgs, gotAddr)
	}
}

func TestUDPSenderLoopback(t *testing.T) {
	pc, err := (&net.ListenConfig{}).ListenPacket(context.Background(), "udp4", "127.0.0.1:0")
	if err != nil {
		t.Skip("no loopback UDP:", err)
	}
	defer func() { _ = pc.Close() }()
	payload, _ := MagicPacket("aa:bb:cc:dd:ee:ff")
	if err := UDPSender(context.Background(), pc.LocalAddr().String(), payload); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 200)
	_ = pc.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err := pc.ReadFrom(buf)
	if err != nil || !bytes.Equal(buf[:n], payload) {
		t.Fatalf("received %d bytes: %v", n, err)
	}
}

func TestPoolLockRisk(t *testing.T) {
	if PoolLockRisk("encryptionroot\ttank/enc\nkeylocation\tprompt\n") == "" {
		t.Error("a passphrase-prompting pool must warn")
	}
	for name, in := range map[string]string{
		"unencrypted": "encryptionroot\t-\nkeylocation\tnone\n",
		"key file":    "encryptionroot\ttank/enc\nkeylocation\tfile:///root/key\n",
		"empty":       "",
		"garbage":     "no tabs here",
	} {
		if w := PoolLockRisk(in); w != "" {
			t.Errorf("%s warned: %s", name, w)
		}
	}
}

func TestStateStoreRoundTripAndCorruption(t *testing.T) {
	dir := t.TempDir()
	s := StateStore{Path: filepath.Join(dir, "sub", "state.json")}
	st, err := s.Load()
	if err != nil || len(st.Jobs) != 0 {
		t.Fatalf("missing file: %v %v", st, err)
	}
	st.Jobs["home"] = JobState{Job: "home", LastAttempt: t0, LastSuccess: t0, Bytes: 5, Result: ResultOK, SnapshotName: "home-x"}
	if err := s.Save(st); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil || got.Jobs["home"].Bytes != 5 || !got.Jobs["home"].LastSuccess.Equal(t0) {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	fi, _ := os.Stat(s.Path)
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("state must be private: %v", fi.Mode())
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "sub", ".state-*")); len(left) != 0 {
		t.Errorf("temporary files left: %v", left)
	}
	if err := os.WriteFile(s.Path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err = s.Load()
	if !errors.Is(err, ErrCorruptState) || got.Jobs == nil {
		t.Fatalf("corrupt: %v %v", got, err)
	}
	if err := s.Save(got); err != nil { // an advisory record heals by being rewritten
		t.Fatal(err)
	}
	if _, err := (StateStore{Path: filepath.Join(dir, "sub", "state.json", "x")}).Load(); err == nil {
		t.Error("unreadable path must report an error")
	}
	if got := (State{Jobs: map[string]JobState{"b": {Job: "b"}, "a": {Job: "a"}}}).Sorted(); got[0].Job != "a" {
		t.Error("sorted")
	}
}

func TestExcerptBoundsAndSanitizes(t *testing.T) {
	got := Excerpt("line one\n\tline two\x1b[31m  " + strings.Repeat("é", 400))
	if len(got) > MaxErrorExcerpt+3 || strings.ContainsAny(got, "\n\t\x1b") || !strings.HasSuffix(got, "...") || !strings.HasPrefix(got, "line one line two") {
		t.Fatalf("excerpt %q", got)
	}
	if Excerpt("short") != "short" {
		t.Error("short messages unchanged")
	}
}

func TestRecoveryHelpers(t *testing.T) {
	if d, bad := ClockSkew(t0.Add(10*time.Minute), t0); !bad || d != 10*time.Minute {
		t.Errorf("skew %v %v", d, bad)
	}
	if _, bad := ClockSkew(t0.Add(time.Minute), t0); bad {
		t.Error("small skew must not warn")
	}
	if _, bad := ClockSkew(t0.Add(-time.Hour), t0); bad {
		t.Error("past snapshots are normal")
	}
	j := Job{Name: "home"}
	got := PartialSnapshots([]string{
		"home-20241122T120000Z", "home-20241122T120000Z.checkpoint", "home-20241123T120000Z.checkpoint.4",
		"home-2-20241122T120000Z.checkpoint", "other-20241122T120000Z.checkpoint", "homework.checkpoint", "home-x.checkpoint"}, j)
	if !reflect.DeepEqual(got, []string{"home-20241122T120000Z.checkpoint", "home-20241123T120000Z.checkpoint.4"}) {
		t.Errorf("partials %v", got)
	}
	mounts := "sysfs /sys sysfs rw 0 0\nborgfs /mnt/my\\040backups fuse.borgfs rw 0 0\n/dev/sda1 /home ext4 rw 0 0\n"
	if m := BorgMounts(mounts); !reflect.DeepEqual(m, []string{"/mnt/my backups"}) {
		t.Errorf("mounts %v", m)
	}
	present, missing := ExistingPaths([]string{"/a", "/b"}, func(p string) bool { return p == "/a" })
	if len(present) != 1 || len(missing) != 1 || missing[0] != "/b" {
		t.Errorf("paths %v %v", present, missing)
	}
}

func TestUsageFraction(t *testing.T) {
	if (Usage{}).Fraction() != 0 || (Usage{Used: 1, Total: 4}).Fraction() != 0.25 {
		t.Error("fraction")
	}
	u, err := LocalUsage(t.TempDir())
	if err != nil || u.Total <= 0 || u.Used < 0 || u.Used > u.Total {
		t.Errorf("local usage %+v %v", u, err)
	}
	if _, err := LocalUsage(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Error("missing path")
	}
}

func writeBad(path string) error { return os.WriteFile(path, []byte("{not json"), 0o600) }

func TestFileLockExclusive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sub", "run.lock")
	unlock, ok, err := FileLock(p)
	if err != nil || !ok {
		t.Fatalf("first: %v %v", ok, err)
	}
	if _, ok, err := FileLock(p); err != nil || ok {
		t.Fatalf("second must report busy: %v %v", ok, err)
	}
	unlock()
	u2, ok, err := FileLock(p)
	if err != nil || !ok {
		t.Fatalf("after unlock: %v %v", ok, err)
	}
	u2()
	if _, _, err := FileLock(filepath.Join(p, "x", "y")); err == nil {
		t.Error("unwritable location must be an error")
	}
}

func TestRetentionNeverCrossesJobs(t *testing.T) {
	// Job "home" and job "home-2" share a prefix; the prune match must be anchored on the timestamp.
	o := Retention{Daily: 3}.PruneOptions(Job{Name: "home"}.Prefix())
	if !o.TimestampSuffix || o.Prefix != "home-" {
		t.Fatalf("%+v", o)
	}
}

func TestRouteBroadcastLoopback(t *testing.T) {
	ip, err := RouteBroadcast("127.0.0.1")
	if err != nil {
		t.Skip("no loopback route:", err)
	}
	if !ip.Equal(net.IPv4(127, 255, 255, 255)) {
		t.Errorf("loopback broadcast = %v", ip)
	}
	if _, err := broadcastOfLocal(net.ParseIP("203.0.113.9")); err == nil {
		t.Error("an address no interface owns must fail")
	}
	w, err := NewWake(WakeConfig{HardwareAddr: "aa:bb:cc:dd:ee:ff", Host: "127.0.0.1"}, func(_ context.Context, bc string, _ []byte) error {
		if bc != "127.255.255.255" {
			t.Errorf("derived broadcast %q", bc)
		}
		return nil
	}, nil)
	if err != nil || w(context.Background()) != nil {
		t.Fatalf("wake: %v", err)
	}
}
