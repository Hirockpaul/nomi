// Package secrets stores named secret values on disk and expands
// {{secret:NAME}} templates. Values are only ever read by the egress proxy;
// the daemon API exposes names and metadata, never values.
//
// Storage is one file per secret (mode 0600) in a 0700 directory: protection at
// rest is OS file permissions, not encryption. See docs/THREAT_MODEL.md.
package secrets

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// NameRe is the allowed secret name format.
var NameRe = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// MaxValue is the largest secret value in bytes.
const MaxValue = 16 << 10

var (
	ErrNotFound = errors.New("secret not found")
	ErrInvalid  = errors.New("invalid secret")
)

// ValidateName checks a secret name.
func ValidateName(name string) error {
	if !NameRe.MatchString(name) {
		return fmt.Errorf("%w: name must match %s", ErrInvalid, NameRe)
	}
	return nil
}

// ValidateValue accepts only printable ASCII (and space). Secrets end up in
// HTTP header values, so CR, LF, NUL and other control bytes are refused to
// rule out header injection.
func ValidateValue(v []byte) error {
	if len(v) == 0 {
		return fmt.Errorf("%w: value is empty", ErrInvalid)
	}
	if len(v) > MaxValue {
		return fmt.Errorf("%w: value exceeds %d bytes", ErrInvalid, MaxValue)
	}
	for _, b := range v {
		if b < 0x20 || b > 0x7e {
			return fmt.Errorf("%w: value may contain only printable ASCII (no newlines or control characters)", ErrInvalid)
		}
	}
	return nil
}

// Meta describes a stored secret without revealing it.
type Meta struct {
	Name      string    `json:"name"`
	UpdatedAt time.Time `json:"updated_at"`
	Bytes     int       `json:"bytes"`
}

// Store is a directory of secrets.
type Store struct{ Dir string }

func (s Store) path(name string) string { return filepath.Join(s.Dir, name) }

// Set creates or replaces a secret atomically.
func (s Store) Set(name string, value []byte) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	if err := ValidateValue(value); err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	// The proxy container reads this directory as the same uid; keep it private.
	if err := os.Chmod(s.Dir, 0o700); err != nil {
		return err
	}
	tmp := s.path("." + name + ".tmp")
	if err := os.WriteFile(tmp, value, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path(name))
}

// Get returns a secret's value. Only the egress proxy should call this.
func (s Store) Get(name string) ([]byte, error) {
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(s.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	return b, err
}

// Exists reports whether a secret is stored.
func (s Store) Exists(name string) bool {
	if ValidateName(name) != nil {
		return false
	}
	_, err := os.Stat(s.path(name))
	return err == nil
}

// Delete removes a secret.
func (s Store) Delete(name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	err := os.Remove(s.path(name))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// List returns metadata for all secrets, sorted by name.
func (s Store) List() ([]Meta, error) {
	des, err := os.ReadDir(s.Dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Meta{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Meta{}
	for _, de := range des {
		if de.IsDir() || !NameRe.MatchString(de.Name()) {
			continue
		}
		if fi, err := de.Info(); err == nil {
			out = append(out, Meta{Name: de.Name(), UpdatedAt: fi.ModTime().UTC(), Bytes: int(fi.Size())})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

var refRe = regexp.MustCompile(`\{\{secret:([A-Z][A-Z0-9_]{0,63})\}\}`)

// References returns the secret names used by a template, in order, deduplicated.
func References(tmpl string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range refRe.FindAllStringSubmatch(tmpl, -1) {
		if !seen[m[1]] {
			seen[m[1]] = true
			out = append(out, m[1])
		}
	}
	return out
}

// HasMalformedRef reports whether the template contains "{{" that is not a
// valid {{secret:NAME}} reference (a typo that would otherwise be sent literally).
func HasMalformedRef(tmpl string) bool {
	return strings.Contains(refRe.ReplaceAllString(tmpl, ""), "{{")
}

// Expand substitutes every {{secret:NAME}} using get. It returns the result and
// the secret values that were substituted (so callers can scrub them from
// responses). The result is re-validated: it must be a legal header value.
func Expand(tmpl string, get func(name string) ([]byte, error)) (string, [][]byte, error) {
	var used [][]byte
	var firstErr error
	out := refRe.ReplaceAllStringFunc(tmpl, func(m string) string {
		name := refRe.FindStringSubmatch(m)[1]
		v, err := get(name)
		if err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("secret %s: %w", name, err)
			}
			return ""
		}
		if err := ValidateValue(v); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("secret %s: %w", name, err)
		}
		used = append(used, v)
		return string(v)
	})
	if firstErr != nil {
		return "", nil, firstErr
	}
	if err := ValidateValue([]byte(out)); err != nil {
		return "", nil, err
	}
	return out, used, nil
}
