package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// ErrNoKey means `nomi backup init` has not been run.
var ErrNoKey = errors.New("backups are not set up: run `nomi backup init` (it creates the key that encrypts them)")

// Service runs backups for the daemon.
type Service struct {
	DataDir  string
	Dir      string
	External []string
	KeepLast int
	KeepFor  time.Duration
	// RecipientPath holds the public key; it contains nothing secret.
	RecipientPath string
	// Quiesce freezes computers around fn (nil = no freezing).
	Quiesce func(ctx context.Context, fn func() error) error
	// Extras returns files to add (agent list, vault master key). May be nil.
	Extras func() (map[string][]byte, error)
	// AuditHead returns the audit chain head hash for the manifest. May be nil.
	AuditHead func() string
	Version   string
	Now       func() time.Time

	mu sync.Mutex
}

// Outcome is the result of one backup run.
type Outcome struct {
	Result
	Copies  []string `json:"copies"`
	Pruned  []string `json:"pruned"`
	Frozen  bool     `json:"frozen"`
	Warning []string `json:"warnings,omitempty"`
}

// Configured reports whether a backup key has been set up.
func (s *Service) Configured() bool {
	_, err := os.Stat(s.RecipientPath)
	return err == nil
}

// InitKey creates the backup keypair, stores the public half, and returns the
// private half ONCE. It refuses to replace an existing key (old backups would
// still need the old key, and silently switching would hide that).
func (s *Service) InitKey() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Configured() {
		return "", errors.New("a backup key already exists; to replace it, remove " + s.RecipientPath + " (existing backups still need their old key)")
	}
	pub, priv, err := GenerateKey()
	if err != nil {
		return "", err
	}
	return priv, SaveRecipient(s.RecipientPath, pub)
}

// Create makes a backup now: write, copy to every external directory, verify
// the copies, then apply retention everywhere.
func (s *Service) Create(ctx context.Context, freeze bool) (Outcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Now == nil {
		s.Now = time.Now
	}
	pub, err := LoadRecipient(s.RecipientPath)
	if errors.Is(err, os.ErrNotExist) {
		return Outcome{}, ErrNoKey
	}
	if err != nil {
		return Outcome{}, err
	}
	extras := map[string][]byte{}
	if s.Extras != nil {
		if extras, err = s.Extras(); err != nil {
			return Outcome{}, err
		}
	}
	head := ""
	if s.AuditHead != nil {
		head = s.AuditHead()
	}
	name := "nomi-" + s.Now().UTC().Format("20060102-150405") + ".nbk"
	dst := filepath.Join(s.Dir, name)
	out := Outcome{Frozen: freeze && s.Quiesce != nil}
	run := func() error {
		var rerr error
		out.Result, rerr = Create(dst, pub, Options{DataDir: s.DataDir, Extra: extras, NomiVersion: s.Version, AuditHead: head, Now: s.Now})
		return rerr
	}
	if out.Frozen {
		err = s.Quiesce(ctx, run)
	} else {
		err = run()
	}
	for _, v := range extras { // do not leave key material around in memory longer than needed
		for i := range v {
			v[i] = 0
		}
	}
	if err != nil {
		return Outcome{}, err
	}
	if err := CheckFile(dst); err != nil {
		return Outcome{}, fmt.Errorf("backup was written but failed its own checksum: %w", err)
	}
	for _, ext := range s.External {
		cp, cerr := copyChecked(dst, ext)
		if cerr != nil {
			out.Warning = append(out.Warning, fmt.Sprintf("copy to %s failed: %v", ext, cerr))
			continue
		}
		out.Copies = append(out.Copies, cp)
	}
	for _, d := range append([]string{s.Dir}, s.External...) {
		if rm, perr := Prune(d, s.KeepLast, s.KeepFor, s.Now()); perr != nil {
			out.Warning = append(out.Warning, fmt.Sprintf("cleanup of %s failed: %v", d, perr))
		} else {
			out.Pruned = append(out.Pruned, rm...)
		}
	}
	if len(out.Copies) == 0 && len(s.External) == 0 {
		out.Warning = append(out.Warning, "no external destination configured (backup_external): this backup is on the same machine as the data it protects")
	}
	return out, nil
}

// copyChecked copies a backup and its checksum into dir and verifies the copy.
func copyChecked(src, dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, filepath.Base(src))
	for _, suffix := range []string{"", ".sha256"} {
		in, err := os.Open(src + suffix)
		if err != nil {
			return "", err
		}
		tmp := dst + suffix + ".partial"
		out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			in.Close()
			return "", err
		}
		_, cerr := io.Copy(out, in)
		in.Close()
		if serr := out.Sync(); cerr == nil {
			cerr = serr
		}
		if err := out.Close(); cerr == nil {
			cerr = err
		}
		if cerr != nil {
			os.Remove(tmp)
			return "", cerr
		}
		if err := os.Rename(tmp, dst+suffix); err != nil {
			return "", err
		}
	}
	if err := CheckFile(dst); err != nil {
		os.Remove(dst)
		os.Remove(dst + ".sha256")
		return "", err
	}
	return dst, nil
}

// Status summarises the backup setup.
type Status struct {
	Configured bool     `json:"configured"`
	Dir        string   `json:"dir"`
	External   []string `json:"external"`
	KeepLast   int      `json:"keep_last"`
	KeepDays   int      `json:"keep_days"`
	Backups    []Info   `json:"backups"`
}

func (s *Service) Status() (Status, error) {
	l, err := List(s.Dir)
	return Status{Configured: s.Configured(), Dir: s.Dir, External: append([]string{}, s.External...),
		KeepLast: s.KeepLast, KeepDays: int(s.KeepFor / (24 * time.Hour)), Backups: l}, err
}
