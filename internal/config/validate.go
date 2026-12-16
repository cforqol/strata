// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type rawFile struct {
	Destination *rawDest   `toml:"destination"`
	Index       *rawIndex  `toml:"index"`
	Notify      *rawNotify `toml:"notify"`
	Job         []rawJob   `toml:"job"`
}

type rawNotify struct {
	Desktop *bool   `toml:"desktop"`
	Webhook *string `toml:"webhook"`
}

type rawDest struct {
	Host              *string  `toml:"host"`
	User              *string  `toml:"user"`
	Port              *int64   `toml:"port"`
	RepoPath          *string  `toml:"repo_path"`
	PassphraseFile    *string  `toml:"passphrase_file"`
	PassphraseCommand []string `toml:"passphrase_command"`
	HardwareAddr      *string  `toml:"hardware_addr"`
	Broadcast         *string  `toml:"broadcast"`
	WakeTimeout       *string  `toml:"wake_timeout"`
	WakeRelay         *string  `toml:"wake_relay"`
	Dataset           *string  `toml:"dataset"`
	SafetyRetention   *string  `toml:"safety_snapshot_retention"`
	AppendOnly        *bool    `toml:"append_only"`
	StorageAdmin      *string  `toml:"storage_admin"`
}

type rawIndex struct {
	Path       *string `toml:"path"`
	AutoUpdate *bool   `toml:"auto_update"`
}

type rawJob struct {
	Name        *string  `toml:"name"`
	Paths       []string `toml:"paths"`
	Exclude     []string `toml:"exclude"`
	Retention   *string  `toml:"retention"`
	Compression *string  `toml:"compression"`
	PreHook     []string `toml:"pre_hook"`
	PostHook    []string `toml:"post_hook"`
}

var (
	hostRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:-]{0,252}$`)
	userRe    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9._-]{0,63}$`)
	adminRe   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9._-]{0,63}@[A-Za-z0-9][A-Za-z0-9._:-]{0,252}$`)
	jobNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	datasetRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,254}$`)
	compRe    = regexp.MustCompile(`^(none|lz4|(zstd|zlib|lzma)(,\d{1,2})?|auto(,(lz4|zstd|zlib|lzma)(,\d{1,2})?)?)$`)
	retentRe  = regexp.MustCompile(`^\s*((hourly|daily|weekly|monthly|yearly)=\d{1,4}\s*)+$`)
)

// validator accumulates the first error with the position of its key.
type validator struct {
	file string
	src  []byte
	home string
}

func (v *validator) fail(table string, occurrence int, key, format string, args ...any) *Error {
	return &Error{File: v.file, Line: findKeyLine(v.src, table, occurrence, key), Msg: fmt.Sprintf(format, args...)}
}

// Parse validates src (the main configuration file) and applies defaults.
func Parse(src []byte, file string, env Env) (*Config, error) {
	var raw rawFile
	if err := decodeStrict(src, file, &raw); err != nil {
		return nil, err
	}
	v := &validator{file: file, src: src, home: env.Home}
	cfg := &Config{Source: file}
	if err := v.destination(raw.Destination, &cfg.Destination); err != nil {
		return nil, err
	}
	idx := Index{Path: env.DefaultIndexPath(), AutoUpdate: true}
	if raw.Index != nil {
		if raw.Index.Path != nil {
			p, err := ExpandHome(*raw.Index.Path, v.home)
			if err != nil || p == "" || !isAbs(p) {
				return nil, v.fail("index", 0, "path", "index path must be absolute or start with ~/")
			}
			idx.Path = p
		}
		if raw.Index.AutoUpdate != nil {
			idx.AutoUpdate = *raw.Index.AutoUpdate
		}
	}
	cfg.Index = idx
	if raw.Notify != nil {
		if raw.Notify.Desktop != nil {
			cfg.Notify.Desktop = *raw.Notify.Desktop
		}
		if raw.Notify.Webhook != nil {
			if err := checkWebhook(*raw.Notify.Webhook); err != nil {
				// The address may hold a secret token: it is never echoed.
				return nil, v.fail("notify", 0, "webhook", "%v", err)
			}
			cfg.Notify.Webhook = *raw.Notify.Webhook
		}
	}
	seen := map[string]bool{}
	for i, rj := range raw.Job {
		j, err := v.job(i, rj)
		if err != nil {
			return nil, err
		}
		if seen[j.Name] {
			return nil, v.fail("job", i, "name", "duplicate job name %q", j.Name)
		}
		seen[j.Name] = true
		cfg.Jobs = append(cfg.Jobs, j)
	}
	return cfg, nil
}

// checkWebhook accepts https addresses, and http only for loopback hosts.
func checkWebhook(raw string) error {
	if raw == "" || len(raw) > 2000 || strings.ContainsAny(raw, "\x00\r\n \t") {
		return fmt.Errorf("webhook must be a single URL")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("webhook must be a valid URL")
	}
	switch h := u.Hostname(); {
	case u.Scheme == "https":
	case u.Scheme == "http" && (h == "localhost" || h == "127.0.0.1" || h == "::1"):
	default:
		return fmt.Errorf("webhook must use https (plain http is allowed only for localhost)")
	}
	return nil
}

func isAbs(p string) bool { return strings.HasPrefix(p, "/") }

func (v *validator) destination(r *rawDest, d *Destination) *Error {
	if r == nil {
		return &Error{File: v.file, Line: 1, Msg: "missing [destination] section (repo_path is required)"}
	}
	str := func(p *string) string {
		if p == nil {
			return ""
		}
		return *p
	}
	d.Host, d.User = str(r.Host), str(r.User)
	if d.Host != "" {
		if !hostRe.MatchString(d.Host) {
			return v.fail("destination", 0, "host", "host %q is not a valid host name or address", d.Host)
		}
		if d.User == "" {
			return v.fail("destination", 0, "host", "user is required when host is set")
		}
		if !userRe.MatchString(d.User) {
			return v.fail("destination", 0, "user", "user %q is not a valid account name", d.User)
		}
	} else if d.User != "" {
		return v.fail("destination", 0, "user", "user is set but host is not (a local repository has neither)")
	}
	if r.Port != nil {
		if d.Host == "" || *r.Port < 1 || *r.Port > 65535 {
			return v.fail("destination", 0, "port", "port must be 1-65535 and needs a host")
		}
		d.Port = int(*r.Port)
	}
	d.RepoPath = str(r.RepoPath)
	if d.RepoPath == "" || strings.ContainsAny(d.RepoPath, "\x00\n\r") {
		return v.fail("destination", 0, "repo_path", "repo_path is required and must not contain control characters")
	}
	if d.Host == "" {
		p, err := ExpandHome(d.RepoPath, v.home)
		if err != nil || !isAbs(p) {
			return v.fail("destination", 0, "repo_path", "a local repository path must be absolute or start with ~/")
		}
		d.RepoPath = p
	}
	if r.PassphraseFile != nil && len(r.PassphraseCommand) > 0 {
		return v.fail("destination", 0, "passphrase_command", "set either passphrase_file or passphrase_command, not both")
	}
	if r.PassphraseFile != nil {
		p, err := ExpandHome(*r.PassphraseFile, v.home)
		if err != nil || !isAbs(p) {
			return v.fail("destination", 0, "passphrase_file", "passphrase_file must be absolute or start with ~/")
		}
		d.PassphraseFile = p
	}
	if r.PassphraseCommand != nil {
		if len(r.PassphraseCommand) == 0 || r.PassphraseCommand[0] == "" {
			return v.fail("destination", 0, "passphrase_command", "passphrase_command must be a non-empty argument list, for example [\"pass\", \"show\", \"borg\"]")
		}
		d.PassphraseCommand = r.PassphraseCommand
	}
	if r.HardwareAddr != nil {
		if _, err := net.ParseMAC(*r.HardwareAddr); err != nil {
			return v.fail("destination", 0, "hardware_addr", "hardware_addr %q is not a MAC address", *r.HardwareAddr)
		}
		d.HardwareAddr = *r.HardwareAddr
	}
	if r.Broadcast != nil {
		if net.ParseIP(*r.Broadcast) == nil {
			return v.fail("destination", 0, "broadcast", "broadcast %q is not an IP address", *r.Broadcast)
		}
		d.Broadcast = *r.Broadcast
	}
	d.WakeTimeout = DefaultWakeTimeout
	if r.WakeTimeout != nil {
		t, err := ParseSpan(*r.WakeTimeout)
		if err != nil || t > 24*time.Hour {
			return v.fail("destination", 0, "wake_timeout", "wake_timeout must be a duration such as \"180s\" or \"3m\" (at most 24h)")
		}
		d.WakeTimeout = t
	}
	if r.WakeRelay != nil {
		if !hostRe.MatchString(*r.WakeRelay) {
			return v.fail("destination", 0, "wake_relay", "wake_relay %q is not a valid host name or address", *r.WakeRelay)
		}
		d.WakeRelay = *r.WakeRelay
	}
	if r.Dataset != nil {
		if !datasetRe.MatchString(*r.Dataset) || strings.Contains(*r.Dataset, "..") {
			return v.fail("destination", 0, "dataset", "dataset %q is not a valid storage dataset name", *r.Dataset)
		}
		d.Dataset = *r.Dataset
	}
	d.AppendOnly = d.Host != ""
	if r.AppendOnly != nil {
		d.AppendOnly = *r.AppendOnly
	}
	if r.StorageAdmin != nil {
		if !adminRe.MatchString(*r.StorageAdmin) {
			return v.fail("destination", 0, "storage_admin", "storage_admin %q must look like user@host", *r.StorageAdmin)
		}
		d.StorageAdmin = *r.StorageAdmin
	}
	d.SafetyRetention = DefaultSafetyRetention
	if r.SafetyRetention != nil {
		t, err := ParseSpan(*r.SafetyRetention)
		if err != nil || t <= 0 {
			return v.fail("destination", 0, "safety_snapshot_retention", "safety_snapshot_retention must be a positive duration such as \"30d\"")
		}
		d.SafetyRetention = t
	}
	return nil
}

func (v *validator) job(i int, r rawJob) (Job, *Error) {
	j := Job{Retention: DefaultRetention, Compression: DefaultCompression}
	if r.Name == nil || !jobNameRe.MatchString(*r.Name) {
		return j, v.fail("job", i, "name", "job name is required: lowercase letters, digits, - and _ (max 64)")
	}
	j.Name = *r.Name
	if len(r.Paths) == 0 {
		return j, v.fail("job", i, "paths", "job %q needs at least one path", j.Name)
	}
	for _, p := range r.Paths {
		e, err := ExpandHome(p, v.home)
		if err != nil || !isAbs(e) || strings.ContainsRune(e, 0) {
			return j, v.fail("job", i, "paths", "path %q must be absolute or start with ~/", p)
		}
		j.Paths = append(j.Paths, e)
	}
	j.Exclude = append(append([]string(nil), DefaultExcludes...), r.Exclude...)
	for _, p := range r.Exclude {
		if p == "" || strings.ContainsRune(p, 0) {
			return j, v.fail("job", i, "exclude", "exclusion patterns must be non-empty")
		}
	}
	if r.Retention != nil {
		if len(*r.Retention) > 200 || !retentRe.MatchString(*r.Retention) {
			return j, v.fail("job", i, "retention", "retention %q must look like \"daily=7 weekly=4 monthly=6\" (hourly, daily, weekly, monthly, yearly)", *r.Retention)
		}
		j.Retention = strings.Join(strings.Fields(*r.Retention), " ")
	}
	if r.Compression != nil {
		if !compRe.MatchString(*r.Compression) {
			return j, v.fail("job", i, "compression", "compression %q is not valid (none, lz4, zstd[,N], zlib[,N], lzma[,N], auto,...)", *r.Compression)
		}
		j.Compression = *r.Compression
	}
	for name, hook := range map[string][]string{"pre_hook": r.PreHook, "post_hook": r.PostHook} {
		if hook != nil && (len(hook) == 0 || hook[0] == "") {
			return j, v.fail("job", i, name, "%s must be a non-empty argument list, never a shell string", name)
		}
	}
	j.PreHook, j.PostHook = r.PreHook, r.PostHook
	return j, nil
}

// ParseSpan parses a duration like "180s", "3m", "12h" or "30d" (days are
// accepted because time.ParseDuration has no day unit).
func ParseSpan(s string) (time.Duration, error) {
	if strings.HasSuffix(s, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil || n < 0 || n > 36500 {
			return 0, fmt.Errorf("invalid span %q", s)
		}
		return time.Duration(n) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid span %q", s)
	}
	return d, nil
}

// ValidAdminTarget reports whether s looks like user@host.
func ValidAdminTarget(s string) bool { return adminRe.MatchString(s) }

// ValidHost reports whether s is a plausible host name or address.
func ValidHost(s string) bool { return hostRe.MatchString(s) }

// findKeyLine returns the 1-based line of key inside the occurrence-th
// instance of table (a [table] or [[table]] header), the header line if the
// key is absent, or 1 when the table cannot be found.
func findKeyLine(src []byte, table string, occurrence int, key string) int {
	lines := strings.Split(string(src), "\n")
	seen, header := -1, 1
	in := false
	for i, ln := range lines {
		t := strings.TrimSpace(ln)
		if strings.HasPrefix(t, "[") {
			name := strings.Trim(t, "[] \t")
			if h := strings.Index(name, "#"); h >= 0 {
				name = strings.TrimSpace(strings.Trim(name[:h], "[] \t"))
			}
			in = name == table
			if in {
				seen++
				if seen == occurrence {
					header = i + 1
				}
			}
			continue
		}
		if in && seen == occurrence && key != "" {
			k, _, ok := strings.Cut(t, "=")
			if ok && strings.TrimSpace(k) == key {
				return i + 1
			}
		}
	}
	return header
}
