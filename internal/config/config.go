// SPDX-License-Identifier: AGPL-3.0-or-later

// Package config loads the user's single configuration file and the
// tool-owned overlay (plan 10). The format is TOML, chosen because every value
// has an explicit type (no implicit inference), duplicate keys are a syntax
// error, and parse errors carry exact positions; see docs/adr/0009. The loader
// never writes the user's file after init. It must not be imported by
// internal/core or internal/adapter (enforced by internal/arch).
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	toml "github.com/pelletier/go-toml/v2"
)

// maxFileSize bounds what the loader will read.
const maxFileSize = 1 << 20

// Defaults (plan 10.2).
const (
	DefaultWakeTimeout     = 180 * time.Second
	DefaultSafetyRetention = 30 * 24 * time.Hour
	DefaultRetention       = "daily=7 weekly=4 monthly=6"
	DefaultCompression     = "zstd,3"
)

// DefaultExcludes is the standard exclusion set applied to every job (plan 8.1).
var DefaultExcludes = []string{"*/.cache", "*/Cache", "*/node_modules/.cache", "*/.Trash*", "*/lost+found"}

// Error is a configuration error with the exact file and line (plan 10.3).
type Error struct {
	File string
	Line int // 1-based; 0 when unknown
	Col  int
	Msg  string
	Err  error
}

func (e *Error) Error() string {
	loc := e.File
	if e.Line > 0 {
		loc = fmt.Sprintf("%s:%d", e.File, e.Line)
		if e.Col > 0 {
			loc = fmt.Sprintf("%s:%d", loc, e.Col)
		}
	}
	return loc + ": " + e.Msg
}

func (e *Error) Unwrap() error { return e.Err }

// ErrConfig is matched by errors.Is for any *Error, so callers can map to exit code 4.
var ErrConfig = errors.New("configuration error")

// Is reports that every *Error is a configuration error.
func (e *Error) Is(target error) bool { return target == ErrConfig }

// Destination is where the repository lives and how to reach and wake it.
type Destination struct {
	Host              string // empty means a local repository
	User              string
	Port              int
	RepoPath          string
	PassphraseFile    string   // expanded; mutually exclusive with PassphraseCommand
	PassphraseCommand []string // argv, never a shell string
	HardwareAddr      string   // MAC for wake-on-LAN
	Broadcast         string
	WakeTimeout       time.Duration
	WakeRelay         string
	Dataset           string
	SafetyRetention   time.Duration
	// AppendOnly records that the server refuses deletions (plan 9.4). It is
	// the only setting that makes purge unavailable. Absent in the file it
	// defaults to true for a remote repository and false for a local one.
	AppendOnly bool
	// StorageAdmin is the ssh target (user@host) that may manage the dataset;
	// the restricted backup key cannot. Empty means the destination host as
	// the default ssh user, or this machine when the repository is local.
	StorageAdmin string
}

// RepoURL returns the location to hand to borg. A relative path on a remote
// host is relative to the account's home ("/./" form).
func (d Destination) RepoURL() string {
	if d.Host == "" {
		return d.RepoPath
	}
	host := d.Host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	u := "ssh://" + d.User + "@" + host
	if d.Port != 0 {
		u += fmt.Sprintf(":%d", d.Port)
	}
	if strings.HasPrefix(d.RepoPath, "/") {
		return u + d.RepoPath
	}
	return u + "/./" + d.RepoPath
}

// Index configures the derived index.
type Index struct {
	Path       string
	AutoUpdate bool
}

// Notify configures the optional notification channels (plan 17). The
// journal always receives them.
type Notify struct {
	Desktop bool
	// Webhook is an https address that receives a JSON message; it may hold a
	// secret token and is never printed.
	Webhook string
}

// Job is a named set of paths to protect (plan 8.1).
type Job struct {
	Name        string
	Paths       []string
	Exclude     []string
	Retention   string
	Compression string
	PreHook     []string
	PostHook    []string
	// OverlayPaths are the paths the overlay added (a subset of Paths), so a
	// removal can tell what the user's own file defines.
	OverlayPaths []string
}

// Config is the validated, merged configuration.
type Config struct {
	Destination Destination
	Index       Index
	Notify      Notify
	Jobs        []Job
	Source      string // path of the main file
	// OverlayOrphans names overlay jobs the main file no longer defines; their entries are ignored.
	OverlayOrphans []string
	// Warnings are non-fatal findings about the configuration's surroundings.
	Warnings []string
}

// Env locates files; it is injected so tests need no real home directory.
type Env struct {
	Home   string
	Getenv func(string) string
}

// DefaultEnv returns the process environment.
func DefaultEnv() Env {
	h, _ := os.UserHomeDir()
	return Env{Home: h, Getenv: os.Getenv}
}

func (e Env) dir(xdgVar, fallback string) string {
	if d := e.Getenv(xdgVar); d != "" && filepath.IsAbs(d) {
		return d
	}
	return filepath.Join(e.Home, fallback)
}

// DefaultConfigPath is the user's configuration file.
func (e Env) DefaultConfigPath() string {
	return filepath.Join(e.dir("XDG_CONFIG_HOME", ".config"), "strata", "config.toml")
}

// OverlayPath is the tool-owned overlay (plan 10.1).
func (e Env) OverlayPath() string {
	return filepath.Join(e.dir("XDG_STATE_HOME", ".local/state"), "strata", "overlay.toml")
}

// DefaultIndexPath is the standard state directory location of the index.
func (e Env) DefaultIndexPath() string {
	return filepath.Join(e.dir("XDG_STATE_HOME", ".local/state"), "strata", "index.sqlite")
}

// UnitDir is where systemd user units live.
func (e Env) UnitDir() string {
	return filepath.Join(e.dir("XDG_CONFIG_HOME", ".config"), "systemd", "user")
}

// DefaultStatePath is the run record (plan 8.6).
func (e Env) DefaultStatePath() string {
	return filepath.Join(e.dir("XDG_STATE_HOME", ".local/state"), "strata", "state.json")
}

// DefaultLockPath is the local run lock (plan 8.2 stage 1).
func (e Env) DefaultLockPath() string {
	return filepath.Join(e.dir("XDG_STATE_HOME", ".local/state"), "strata", "run.lock")
}

// ExpandHome expands a leading "~" or "~/" to home. "~user" is rejected.
func ExpandHome(p, home string) (string, error) {
	switch {
	case p == "~":
		return home, nil
	case strings.HasPrefix(p, "~/"):
		return filepath.Join(home, p[2:]), nil
	case strings.HasPrefix(p, "~"):
		return "", errors.New("only ~ and ~/ are supported, not ~user")
	}
	return p, nil
}

func readBounded(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- user-chosen config path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxFileSize {
		return nil, fmt.Errorf("file is larger than %d bytes", maxFileSize)
	}
	return b, nil
}

// Load reads and validates the main file, then merges the overlay when it exists.
func Load(path string, env Env) (*Config, error) {
	// The file can name hooks and a passphrase command that strata will run:
	// it must not be editable by anyone else.
	if err := checkTrusted(path); err != nil {
		return nil, &Error{File: path, Msg: err.Error(), Err: err}
	}
	src, err := readBounded(path)
	if err != nil {
		return nil, &Error{File: path, Msg: "cannot read configuration: " + sanitizeErr(err), Err: err}
	}
	cfg, err := Parse(src, path, env)
	if err != nil {
		return nil, err
	}
	if w := dirWarning(path); w != "" {
		cfg.Warnings = append(cfg.Warnings, w)
	}
	ov := env.OverlayPath()
	if err := checkTrusted(ov); err != nil {
		return nil, &Error{File: ov, Msg: strings.Replace(err.Error(), "configuration file", "overlay file", 1), Err: err}
	}
	osrc, err := readBounded(ov)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return cfg, nil
	case err != nil:
		return nil, &Error{File: ov, Msg: "cannot read overlay: " + sanitizeErr(err), Err: err}
	}
	if err := mergeOverlay(cfg, osrc, ov, env); err != nil {
		return nil, err
	}
	return cfg, nil
}

func sanitizeErr(err error) string {
	var pe *os.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// decodeStrict decodes TOML rejecting unknown keys, turning every failure
// into an *Error with the exact position.
func decodeStrict(src []byte, file string, out any) error {
	dec := toml.NewDecoder(bytes.NewReader(src))
	dec.DisallowUnknownFields()
	err := dec.Decode(out)
	if err == nil {
		return nil
	}
	var sm *toml.StrictMissingError
	if errors.As(err, &sm) && len(sm.Errors) > 0 {
		row, col := sm.Errors[0].Position()
		return &Error{File: file, Line: row, Col: col, Msg: "unknown key " + keyOf(&sm.Errors[0]), Err: err}
	}
	var de *toml.DecodeError
	if errors.As(err, &de) {
		row, col := de.Position()
		return &Error{File: file, Line: row, Col: col, Msg: de.Error(), Err: err}
	}
	return &Error{File: file, Msg: err.Error(), Err: err}
}

func keyOf(de *toml.DecodeError) string {
	k := de.Key()
	if len(k) == 0 {
		return "(unnamed)"
	}
	return strings.Join(k, ".")
}
