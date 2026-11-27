package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/Hirockpaul/nomi/internal/client"
	"github.com/Hirockpaul/nomi/internal/config"
)

// A session file holds the administrator's session token. It is only a
// convenience: the token expires on its own (and `nomi logout` ends it), and
// it is NOT a substitute for the passphrase. Keep it somewhere short-lived:
// $XDG_RUNTIME_DIR is a per-login tmpfs; the data directory is the fallback.
type sessionFile struct {
	Token   string    `json:"token"`
	Expires time.Time `json:"expires_at"`
}

func sessionPath(cfg config.Config) string {
	if rt := os.Getenv("XDG_RUNTIME_DIR"); rt != "" {
		h := sha256.Sum256([]byte(cfg.Socket))
		return filepath.Join(rt, "nomi", "session-"+hex.EncodeToString(h[:6]))
	}
	return filepath.Join(cfg.DataDir, "session")
}

// loadSession returns a stored session token, or "" if none is usable.
// NOMI_SESSION (for automation) takes precedence.
func loadSession(cfg config.Config) string {
	if t := strings.TrimSpace(os.Getenv("NOMI_SESSION")); t != "" {
		return t
	}
	b, err := os.ReadFile(sessionPath(cfg))
	if err != nil {
		return ""
	}
	var f sessionFile
	if json.Unmarshal(b, &f) != nil || time.Now().After(f.Expires) {
		return ""
	}
	return f.Token
}

func saveSession(cfg config.Config, token string, expiresIn time.Duration) error {
	p := sessionPath(cfg)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(sessionFile{Token: token, Expires: time.Now().Add(expiresIn)})
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func clearSession(cfg config.Config) { _ = os.Remove(sessionPath(cfg)) }

// readSecret prompts on the terminal without echo.
func readSecret(prompt string) (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return "", errors.New("a passphrase is needed but stdin is not a terminal; run `nomi login` in a terminal (or set NOMI_SESSION)")
	}
	fmt.Fprint(os.Stderr, prompt)
	b, err := term.ReadPassword(fd)
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

// loginInteractive prompts for the administrator passphrase, logs in, and stores the session.
func loginInteractive(ctx context.Context, cfg config.Config) (string, error) {
	pass, err := readSecret("Administrator passphrase: ")
	if err != nil {
		return "", err
	}
	r, err := client.New(cfg.Socket).Login(ctx, pass)
	if err != nil {
		return "", err
	}
	if err := saveSession(cfg, r.Token, time.Duration(r.ExpiresIn)*time.Second); err != nil {
		fmt.Fprintln(os.Stderr, "warning: could not store the session:", err)
	}
	return r.Token, nil
}

// newClient returns a client for admin commands: it presents the stored
// session, and if the daemon asks for a login it prompts for the passphrase.
func newClient(cfg config.Config) *client.Client {
	c := client.New(cfg.Socket)
	if t := loadSession(cfg); t != "" {
		c = c.WithBearer(t)
	}
	c.Authenticator = func(ctx context.Context) (string, error) { return loginInteractive(ctx, cfg) }
	return c
}
