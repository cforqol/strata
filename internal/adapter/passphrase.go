// SPDX-License-Identifier: AGPL-3.0-or-later

package adapter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Passphrase describes where the repository passphrase comes from (plan 12):
// a restricted-permission file or a command, never a plaintext environment
// variable. At most one of File and Command may be set; both empty means the
// repository is unencrypted or borg will fail with KindAuth.
type Passphrase struct {
	File    string   // path to a file readable only by its owner
	Command []string // argv; stdout (trailing newline trimmed) is the passphrase
}

// maxPassphrase bounds what we accept from a file or command.
const maxPassphrase = 4096

const passCommandTimeout = 30 * time.Second

func (p Passphrase) empty() bool { return p.File == "" && len(p.Command) == 0 }

// read returns the passphrase bytes. They are never logged.
func (p Passphrase) read(ctx context.Context) ([]byte, error) {
	switch {
	case p.File != "" && len(p.Command) > 0:
		return nil, errors.New("passphrase: set either file or command, not both")
	case p.File != "":
		return readPassphraseFile(p.File)
	case len(p.Command) > 0:
		ctx, cancel := context.WithTimeout(ctx, passCommandTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, p.Command[0], p.Command[1:]...) // #nosec G204 -- argv only, user-configured
		var out, errb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &limitedBuffer{b: &out, max: maxPassphrase + 2}, &limitedBuffer{b: &errb, max: 4096}
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("passphrase command %q failed: %w", p.Command[0], err)
		}
		return trimPassphrase(out.Bytes())
	}
	return nil, nil
}

func readPassphraseFile(path string) ([]byte, error) {
	f, err := os.Open(path) // #nosec G304 -- user-configured path
	if err != nil {
		return nil, fmt.Errorf("passphrase file: %w", err)
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("passphrase file: %w", err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("passphrase file %s is not a regular file", path)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("passphrase file %s is accessible by group or others (mode %04o); run: chmod 600 %s",
			path, st.Mode().Perm(), path)
	}
	if st.Size() > maxPassphrase {
		return nil, fmt.Errorf("passphrase file %s is larger than %d bytes", path, maxPassphrase)
	}
	b := make([]byte, st.Size())
	if _, err := io.ReadFull(f, b); err != nil {
		return nil, fmt.Errorf("passphrase file: %w", err)
	}
	return trimPassphrase(b)
}

func trimPassphrase(b []byte) ([]byte, error) {
	b = bytes.TrimRight(b, "\r\n")
	if len(b) == 0 {
		return nil, errors.New("passphrase is empty")
	}
	if len(b) > maxPassphrase {
		return nil, fmt.Errorf("passphrase is larger than %d bytes", maxPassphrase)
	}
	return b, nil
}

// pipeFor writes secret into a pipe and returns the read end, to be inherited
// by borg as fd 3 (BORG_PASSPHRASE_FD=3). The secret never appears in argv or
// the environment.
func pipeFor(secret []byte) (*os.File, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	// Passphrases are far below the pipe buffer, so this does not block.
	if _, err := w.Write(append(append([]byte(nil), secret...), '\n')); err != nil {
		_ = r.Close()
		_ = w.Close()
		return nil, err
	}
	_ = w.Close()
	return r, nil
}

// redactor returns a function replacing the secret in text with a marker.
func redactor(secret []byte) func(string) string {
	if len(secret) == 0 {
		return func(s string) string { return s }
	}
	sec := string(secret)
	return func(s string) string { return strings.ReplaceAll(s, sec, "[redacted]") }
}

// limitedBuffer stops a runaway command from filling memory: past max it
// reports an error, which fails the command.
type limitedBuffer struct {
	b   *bytes.Buffer
	max int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.b.Len()+len(p) > l.max {
		return 0, errors.New("passphrase command printed too much")
	}
	return l.b.Write(p)
}
