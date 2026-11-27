package secrets

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os/exec"
	"strings"
)

// Keyring is an OS secret service that can hold the master key so the daemon
// can start unattended. It is optional: without it the daemon starts locked
// and an administrator runs `nomi unlock`.
type Keyring interface {
	// Available reports whether the keyring can be used right now (the tool
	// exists and a secret service answers).
	Available() bool
	Get() ([]byte, error)
	Set(key []byte) error
	Delete() error
}

// ErrNoKeyEntry means the keyring has no Nomi entry.
var ErrNoKeyEntry = errors.New("no master key in the OS keyring")

// SecretTool uses libsecret's `secret-tool` (GNOME Keyring, KeePassXC, ...).
// The key travels over the tool's stdin/stdout, never on a command line.
// Account distinguishes data directories on one machine.
type SecretTool struct{ Account string }

func (SecretTool) bin() (string, bool) {
	p, err := exec.LookPath("secret-tool")
	return p, err == nil
}

// Available probes the secret service with a harmless lookup.
func (s SecretTool) Available() bool {
	p, ok := s.bin()
	if !ok {
		return false
	}
	// exit 1 with no output = service answered, no such entry; anything else
	// (D-Bus errors) writes to stderr or exits >1.
	cmd := exec.Command(p, "lookup", "service", "nomi", "account", "probe-"+s.Account)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return true
	}
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == 1 && stderr.Len() == 0
}

func (s SecretTool) Get() ([]byte, error) {
	p, ok := s.bin()
	if !ok {
		return nil, ErrNoKeyEntry
	}
	out, err := exec.Command(p, "lookup", "service", "nomi", "account", s.Account).Output()
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return nil, ErrNoKeyEntry
	}
	k, err := hex.DecodeString(strings.TrimSpace(string(out)))
	if err != nil || len(k) != 32 {
		return nil, ErrNoKeyEntry
	}
	return k, nil
}

func (s SecretTool) Set(key []byte) error {
	p, ok := s.bin()
	if !ok {
		return errors.New("secret-tool is not installed")
	}
	cmd := exec.Command(p, "store", "--label=Nomi master key", "service", "nomi", "account", s.Account)
	cmd.Stdin = strings.NewReader(hex.EncodeToString(key))
	return cmd.Run()
}

func (s SecretTool) Delete() error {
	p, ok := s.bin()
	if !ok {
		return nil
	}
	_ = exec.Command(p, "clear", "service", "nomi", "account", s.Account).Run()
	return nil
}
