// SPDX-License-Identifier: AGPL-3.0-or-later

package policy

import (
	"regexp"
	"strings"
	"time"
)

// ClockSkewThreshold is how far the newest snapshot may lie in the client's
// future before a warning is shown (plan 19). Snapshots stay valid.
const ClockSkewThreshold = 2 * time.Minute

// ClockSkew reports how far the newest snapshot time is ahead of now, and
// whether that exceeds the threshold. A snapshot from the future means this
// client's clock is behind (or another client's is ahead).
func ClockSkew(newest, now time.Time) (time.Duration, bool) {
	d := newest.Sub(now)
	return d, d > ClockSkewThreshold
}

// PartialSnapshots lists the checkpoint snapshots borg leaves behind when a
// run is interrupted ("<name>.checkpoint" and "<name>.checkpoint.N") that
// belong to the job (plan 18.2: partial snapshots from interrupted runs are
// identified and handled).
func PartialSnapshots(names []string, j Job) []string {
	re := regexp.MustCompile("^" + regexp.QuoteMeta(j.Prefix()) + `\d{8}T\d{6}Z\.checkpoint(\.\d+)?$`)
	var out []string
	for _, n := range names {
		if re.MatchString(n) {
			out = append(out, n)
		}
	}
	return out
}

// BorgMounts returns the mount points of active borg FUSE mounts found in
// the content of the kernel's mount table (plan 18.2: an active mount is
// detected before a run).
func BorgMounts(mounts string) []string {
	var out []string
	for _, line := range strings.Split(mounts, "\n") {
		if head, tail, ok := strings.Cut(line, " - "); ok {
			// mountinfo: "id parent dev root mountpoint opts ... - fstype source opts"
			hf, tf := strings.Fields(head), strings.Fields(tail)
			if len(hf) >= 5 && len(tf) >= 2 && (strings.Contains(tf[0], "borgfs") || tf[1] == "borgfs") {
				out = append(out, unescapeMount(hf[4]))
			}
			continue
		}
		f := strings.Fields(line)
		if len(f) >= 3 && (f[0] == "borgfs" || f[2] == "fuse.borgfs") {
			out = append(out, unescapeMount(f[1]))
		}
	}
	return out
}

// unescapeMount decodes the octal escapes the kernel uses in the mount table.
func unescapeMount(s string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(s)
}

// ExistingPaths splits a job's paths into those present and those missing
// (an unmounted external drive shows up as missing; plan 19).
func ExistingPaths(paths []string, exists func(string) bool) (present, missing []string) {
	for _, p := range paths {
		if exists(p) {
			present = append(present, p)
		} else {
			missing = append(missing, p)
		}
	}
	return present, missing
}
