// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// Kind classifies an adapter failure so callers (and exit codes, plan 18.1)
// can tell an authentication problem from corruption or an unreachable host.
// Kind is itself an error so it can be used as a target of errors.Is.
type Kind string

// Failure kinds. Keep in sync with docs/adr/0005-typed-error-model.md.
const (
	KindUnknown      Kind = "unknown"
	KindNotInstalled Kind = "not-installed" // borg binary missing
	KindUnsupported  Kind = "unsupported-version"
	KindAuth         Kind = "auth"        // wrong/missing passphrase or ssh key
	KindLock         Kind = "lock"        // repository locked / lock timeout
	KindCorruption   Kind = "corruption"  // integrity failure or inconsistent repo
	KindNotFound     Kind = "not-found"   // repository or archive missing
	KindExists       Kind = "exists"      // archive already exists
	KindUnreachable  Kind = "unreachable" // network / ssh failure
	KindCapacity     Kind = "capacity"    // no space left on destination
	KindTimeout      Kind = "timeout"     // our deadline expired
	KindProtocol     Kind = "protocol"    // borg output did not match the contract
	KindCanceled     Kind = "canceled"    // caller canceled
)

// Error implements error for use as an errors.Is target.
func (k Kind) Error() string { return string(k) }

// Error is the single error type returned by the adapter.
type Error struct {
	Kind     Kind
	Op       string // e.g. "list"
	ExitCode int    // borg exit code, -1 when borg did not run to completion
	MsgID    string // borg message id when provided
	Msg      string // bounded, sanitized, redacted excerpt of borg's complaint
	Err      error  // underlying cause, if any
}

func (e *Error) Error() string {
	s := "borg " + e.Op + ": " + string(e.Kind)
	if e.Msg != "" {
		s += ": " + e.Msg
	}
	return s
}

func (e *Error) Unwrap() error { return e.Err }

// Is matches a Kind target.
func (e *Error) Is(target error) bool {
	k, ok := target.(Kind)
	return ok && k == e.Kind
}

// maxExcerpt bounds the error text kept from borg (plan 8.6: bounded excerpt).
const maxExcerpt = 512

// msgIDKinds maps borg 1.2 message ids to kinds.
var msgIDKinds = map[string]Kind{
	"PassphraseWrong":                       KindAuth,
	"PasswordRetriesExceeded":               KindAuth,
	"NoPassphraseFailure":                   KindAuth,
	"PasscommandFailure":                    KindAuth,
	"KeyfileNotFoundError":                  KindAuth,
	"KeyfileInvalidError":                   KindAuth,
	"KeyfileMismatchError":                  KindAuth,
	"UnencryptedRepo":                       KindAuth,
	"UnknownUnencryptedRepo":                KindAuth,
	"LockTimeout":                           KindLock,
	"LockFailed":                            KindLock,
	"LockError":                             KindLock,
	"LockErrorT":                            KindLock,
	"NotLocked":                             KindLock,
	"NotMyLock":                             KindLock,
	"Repository.DoesNotExist":               KindNotFound,
	"Repository.InvalidRepository":          KindNotFound,
	"Repository.ObjectNotFound":             KindNotFound,
	"Archive.DoesNotExist":                  KindNotFound,
	"Archive.AlreadyExists":                 KindExists,
	"IntegrityError":                        KindCorruption,
	"FileIntegrityError":                    KindCorruption,
	"DecompressionError":                    KindCorruption,
	"Repository.CheckNeeded":                KindCorruption,
	"Repository.AtticRepository":            KindCorruption,
	"Repository.InsufficientFreeSpaceError": KindCapacity,
	"ConnectionClosed":                      KindUnreachable,
	"ConnectionClosedWithHint":              KindUnreachable,
	"ConnectionBrokenWithHint":              KindUnreachable,
}

// textKinds is the fallback for output that carries no msgid (ssh, shell).
// Order matters: first match wins.
var textKinds = []struct {
	needle string
	kind   Kind
}{
	{"permission denied (publickey", KindAuth},
	{"host key verification failed", KindAuth},
	{"is incorrect", KindAuth},
	{"could not resolve hostname", KindUnreachable},
	{"connection refused", KindUnreachable},
	{"connection timed out", KindUnreachable},
	{"no route to host", KindUnreachable},
	{"network is unreachable", KindUnreachable},
	{"connection closed", KindUnreachable},
	{"connection reset", KindUnreachable},
	{"broken pipe", KindUnreachable},
	{"no space left on device", KindCapacity},
	{"failed to create/acquire the lock", KindLock},
	{"does not exist", KindNotFound},
}

type logRecord struct {
	Type    string `json:"type"`
	Level   string `json:"levelname"`
	Message string `json:"message"`
	MsgID   string `json:"msgid"`
}

// classify turns a failed borg run into a typed error. stderr is borg's
// --log-json output, possibly mixed with plain text from ssh.
func classify(op string, exit int, stderr []byte, redact func(string) string) *Error {
	var msgs []string
	var msgID string
	for _, line := range strings.Split(string(stderr), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// borg may print a prompt on the same line before its JSON record.
		if i := strings.Index(line, `{"type":`); i > 0 {
			if prefix := strings.TrimSpace(line[:i]); prefix != "" {
				msgs = append(msgs, prefix)
			}
			line = line[i:]
		}
		var rec logRecord
		if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &rec) == nil && rec.Type == "log_message" {
			if rec.Level == "ERROR" || rec.Level == "CRITICAL" {
				msgs = append(msgs, rec.Message)
				if rec.MsgID != "" && msgID == "" {
					msgID = rec.MsgID
				}
			}
			continue
		}
		msgs = append(msgs, line)
	}
	text := sanitize(redact(strings.Join(msgs, "; ")))
	kind := KindUnknown
	if k, ok := msgIDKinds[msgID]; ok {
		kind = k
	} else {
		lower := strings.ToLower(text)
		for _, tk := range textKinds {
			if strings.Contains(lower, tk.needle) {
				kind = tk.kind
				break
			}
		}
	}
	return &Error{Kind: kind, Op: op, ExitCode: exit, MsgID: msgID, Msg: text}
}

// sanitize strips control characters (terminal escapes, newlines in names)
// and bounds the length.
func sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
			b.WriteRune(' ')
		case unicode.IsControl(r):
			b.WriteRune('?')
		default:
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) > maxExcerpt {
		out = strings.ToValidUTF8(out[:maxExcerpt], "") + "..."
	}
	return out
}

func protocolError(op, format string, args ...any) *Error {
	return &Error{Kind: KindProtocol, Op: op, ExitCode: 0, Msg: fmt.Sprintf(format, args...)}
}

// KindOf returns the Kind of err, KindUnknown for foreign errors, "" for nil.
func KindOf(err error) Kind {
	if err == nil {
		return ""
	}
	var e *Error
	if errors.As(err, &e) {
		return e.Kind
	}
	return KindUnknown
}
