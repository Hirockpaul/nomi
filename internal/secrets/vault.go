package secrets

// Encrypted secret storage.
//
// A random 256-bit master key encrypts every secret with AES-256-GCM (each
// file has its own random nonce; the secret's name is authenticated, so a
// sealed file cannot be moved to another name). The master key is never stored
// in the clear. It is kept in the file keys.json wrapped by one or more
// "slots", like LUKS key slots:
//
//   - a passphrase slot (argon2id -> key-encryption key), used by `nomi unlock`;
//   - a recovery slot, wrapped by a random recovery key that is shown once and
//     is meant to be kept by a human OUTSIDE this machine and OUTSIDE backups.
//
// The unwrapped key lives only in the daemon's memory (optionally also in the
// OS keyring, so the daemon can restart unattended). It is never written to
// the audit log or into an agent's computer.
//
// Because the slots live inside the data directory, a backup of that directory
// restores everything except the ability to decrypt it: restoring on a new
// machine needs the passphrase or the recovery key.

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

var (
	// ErrLocked means the vault exists but the master key is not in memory.
	ErrLocked = errors.New("secret vault is locked: run `nomi unlock`")
	// ErrNotInitialized means no vault has been created (legacy plaintext mode).
	ErrNotInitialized = errors.New("secret vault is not initialized: run `nomi secret init`")
	// ErrBadKey is returned for a wrong passphrase or recovery key.
	ErrBadKey = errors.New("wrong passphrase or recovery key")
	// ErrAlreadyInitialized is returned by Init on an existing vault.
	ErrAlreadyInitialized = errors.New("secret vault already exists")
)

const (
	magic        = "NSEC1\n"
	wrapAAD      = "nomi-master-v1"
	keysFile     = "keys.json"
	vaultSubdir  = "vault"
	sealedSuffix = ".sealed"
	// MinPassphrase is the shortest accepted unlock passphrase.
	MinPassphrase = 12
	recoveryBytes = 32
	recoveryTag   = "NRK-"
)

type slot struct {
	Type    string `json:"type"` // "passphrase" | "recovery"
	Salt    string `json:"salt,omitempty"`
	Time    uint32 `json:"t,omitempty"`
	Memory  uint32 `json:"m,omitempty"`
	Threads uint8  `json:"p,omitempty"`
	Nonce   string `json:"nonce"`
	Wrapped string `json:"wrapped"`
}

type keysDoc struct {
	Version int    `json:"version"`
	Created string `json:"created"`
	// Check lets a raw key (from the OS keyring) be verified without a secret.
	Check string `json:"check"`
	Slots []slot `json:"slots"`
}

// Vault is the encrypted secret store. The zero value is not usable; use OpenVault.
type Vault struct {
	// Argon2 cost for new passphrase slots (tests lower it).
	Time, Memory uint32
	Threads      uint8

	dir string

	mu       sync.Mutex
	key      []byte // nil while locked
	failures []time.Time
	// Now is injectable for tests.
	Now func() time.Time
}

// OpenVault opens (or prepares) the vault in dir (the secrets directory).
func OpenVault(dir string) *Vault {
	return &Vault{dir: dir, Time: 3, Memory: 64 * 1024, Threads: 4, Now: time.Now}
}

func (v *Vault) keysPath() string           { return filepath.Join(v.dir, keysFile) }
func (v *Vault) vaultDir() string           { return filepath.Join(v.dir, vaultSubdir) }
func (v *Vault) sealedPath(n string) string { return filepath.Join(v.vaultDir(), n+sealedSuffix) }

// Initialized reports whether a vault has been created (keys.json exists).
func (v *Vault) Initialized() bool {
	_, err := os.Stat(v.keysPath())
	return err == nil
}

// Locked reports whether the master key is unavailable.
func (v *Vault) Locked() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.key == nil
}

// Lock forgets the master key.
func (v *Vault) Lock() {
	v.mu.Lock()
	defer v.mu.Unlock()
	wipe(v.key)
	v.key = nil
}

func wipe(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

func (v *Vault) kekPassphrase(pass string, s slot) ([]byte, error) {
	salt, err := base64.StdEncoding.DecodeString(s.Salt)
	if err != nil {
		return nil, err
	}
	return argon2.IDKey([]byte(pass), salt, s.Time, s.Memory, s.Threads, 32), nil
}

func kekRecovery(raw []byte) []byte {
	h := sha256.Sum256(append([]byte("nomi-recovery-v1:"), raw...))
	return h[:]
}

func gcm(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func wrap(kek, master []byte) (nonce, wrapped string, err error) {
	g, err := gcm(kek)
	if err != nil {
		return "", "", err
	}
	n := make([]byte, g.NonceSize())
	if _, err := rand.Read(n); err != nil {
		return "", "", err
	}
	return base64.StdEncoding.EncodeToString(n),
		base64.StdEncoding.EncodeToString(g.Seal(nil, n, master, []byte(wrapAAD))), nil
}

func unwrap(kek []byte, s slot) ([]byte, error) {
	g, err := gcm(kek)
	if err != nil {
		return nil, err
	}
	n, err1 := base64.StdEncoding.DecodeString(s.Nonce)
	w, err2 := base64.StdEncoding.DecodeString(s.Wrapped)
	if err1 != nil || err2 != nil || len(n) != g.NonceSize() {
		return nil, ErrBadKey
	}
	m, err := g.Open(nil, n, w, []byte(wrapAAD))
	if err != nil || len(m) != 32 {
		return nil, ErrBadKey
	}
	return m, nil
}

func (v *Vault) loadKeys() (keysDoc, error) {
	var d keysDoc
	b, err := os.ReadFile(v.keysPath())
	if errors.Is(err, os.ErrNotExist) {
		return d, ErrNotInitialized
	}
	if err != nil {
		return d, err
	}
	if err := json.Unmarshal(b, &d); err != nil || d.Version != 1 {
		return d, fmt.Errorf("unreadable %s (version %d)", keysFile, d.Version)
	}
	return d, nil
}

func (v *Vault) saveKeys(d keysDoc) error {
	b, _ := json.MarshalIndent(d, "", "  ")
	tmp := v.keysPath() + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, v.keysPath())
}

func (v *Vault) passphraseSlot(pass string, master []byte) (slot, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return slot{}, err
	}
	s := slot{Type: "passphrase", Salt: base64.StdEncoding.EncodeToString(salt), Time: v.Time, Memory: v.Memory, Threads: v.Threads}
	kek, err := v.kekPassphrase(pass, s)
	if err != nil {
		return slot{}, err
	}
	defer wipe(kek)
	s.Nonce, s.Wrapped, err = wrap(kek, master)
	return s, err
}

func recoverySlot(master []byte) (s slot, display string, err error) {
	raw := make([]byte, recoveryBytes)
	if _, err = rand.Read(raw); err != nil {
		return
	}
	kek := kekRecovery(raw)
	defer wipe(kek)
	s = slot{Type: "recovery"}
	s.Nonce, s.Wrapped, err = wrap(kek, master)
	return s, formatRecovery(raw), err
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func formatRecovery(raw []byte) string {
	s := b32.EncodeToString(raw)
	var parts []string
	for len(s) > 0 {
		n := 4
		if len(s) < n {
			n = len(s)
		}
		parts = append(parts, s[:n])
		s = s[n:]
	}
	return recoveryTag + strings.Join(parts, "-")
}

func parseRecovery(s string) ([]byte, error) {
	s = strings.ToUpper(strings.TrimSpace(s))
	s = strings.NewReplacer("-", "", " ", "").Replace(s)
	if len(s) == b32.EncodedLen(recoveryBytes)+3 { // the NRK tag; the bare key has no tag
		s = strings.TrimPrefix(s, "NRK")
	}
	raw, err := b32.DecodeString(s)
	if err != nil || len(raw) != recoveryBytes {
		return nil, ErrBadKey
	}
	return raw, nil
}

// ValidatePassphrase enforces the unlock passphrase quality rules.
func ValidatePassphrase(p string) error {
	if len([]rune(p)) < MinPassphrase {
		return fmt.Errorf("%w: passphrase must be at least %d characters", ErrInvalid, MinPassphrase)
	}
	seen := map[rune]bool{}
	for _, r := range p {
		seen[r] = true
	}
	if len(seen) < 5 {
		return fmt.Errorf("%w: passphrase is too repetitive", ErrInvalid)
	}
	return nil
}

// Init creates the vault: a random master key wrapped by a passphrase slot and
// a recovery slot. Existing plaintext secrets (a legacy store in the same
// directory) are sealed and the plaintext files securely removed. It returns
// the recovery key, which is NOT stored anywhere and cannot be shown again.
// The vault is left unlocked.
func (v *Vault) Init(passphrase string) (recovery string, migrated []string, err error) {
	if err := ValidatePassphrase(passphrase); err != nil {
		return "", nil, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.Initialized() {
		return "", nil, ErrAlreadyInitialized
	}
	if err := os.MkdirAll(v.vaultDir(), 0o700); err != nil {
		return "", nil, err
	}
	master := make([]byte, 32)
	if _, err := rand.Read(master); err != nil {
		return "", nil, err
	}
	ps, err := v.passphraseSlot(passphrase, master)
	if err != nil {
		return "", nil, err
	}
	rs, rk, err := recoverySlot(master)
	if err != nil {
		return "", nil, err
	}

	// Seal legacy plaintext secrets BEFORE publishing keys.json, so a crash
	// leaves either the old store intact or a complete vault.
	legacy, err := v.legacyFiles()
	if err != nil {
		return "", nil, err
	}
	for _, n := range legacy {
		b, err := os.ReadFile(filepath.Join(v.dir, n))
		if err != nil {
			return "", nil, err
		}
		if err := v.writeSealed(master, n, b); err != nil {
			return "", nil, err
		}
		wipe(b)
	}
	chk, err := makeCheck(master)
	if err != nil {
		return "", nil, err
	}
	doc := keysDoc{Version: 1, Created: v.Now().UTC().Format(time.RFC3339), Check: chk, Slots: []slot{ps, rs}}
	if err := v.saveKeys(doc); err != nil {
		return "", nil, err
	}
	for _, n := range legacy {
		shred(filepath.Join(v.dir, n))
	}
	v.key = master
	return rk, legacy, nil
}

// legacyFiles lists plaintext secret files from the pre-vault layout.
func (v *Vault) legacyFiles() ([]string, error) {
	des, err := os.ReadDir(v.dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, de := range des {
		if !de.IsDir() && NameRe.MatchString(de.Name()) {
			out = append(out, de.Name())
		}
	}
	sort.Strings(out)
	return out, nil
}

// shred overwrites a file before removing it. On modern filesystems (journals,
// copy-on-write, SSD wear levelling) this is best effort, not a guarantee.
func shred(path string) {
	if fi, err := os.Stat(path); err == nil && fi.Mode().IsRegular() {
		if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			_, _ = f.Write(make([]byte, fi.Size()))
			_ = f.Sync()
			f.Close()
		}
	}
	_ = os.Remove(path)
}

func (v *Vault) throttled() bool {
	now := v.Now()
	kept := v.failures[:0]
	for _, t := range v.failures {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	v.failures = kept
	return len(v.failures) >= 5
}

// ErrThrottled is returned after too many failed unlock attempts.
var ErrThrottled = errors.New("too many failed unlock attempts; wait a minute")

func (v *Vault) unlockWith(try func(s slot) ([]byte, error), kind string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.throttled() {
		return ErrThrottled
	}
	d, err := v.loadKeys()
	if err != nil {
		return err
	}
	for _, s := range d.Slots {
		if s.Type != kind {
			continue
		}
		if m, err := try(s); err == nil {
			wipe(v.key)
			v.key = m
			return nil
		}
	}
	v.failures = append(v.failures, v.Now())
	return ErrBadKey
}

// UnlockPassphrase unlocks with the passphrase.
func (v *Vault) UnlockPassphrase(pass string) error {
	return v.unlockWith(func(s slot) ([]byte, error) {
		kek, err := v.kekPassphrase(pass, s)
		if err != nil {
			return nil, err
		}
		defer wipe(kek)
		return unwrap(kek, s)
	}, "passphrase")
}

// UnlockRecovery unlocks with the recovery key.
func (v *Vault) UnlockRecovery(rk string) error {
	raw, err := parseRecovery(rk)
	if err != nil {
		v.mu.Lock()
		v.failures = append(v.failures, v.Now())
		v.mu.Unlock()
		return ErrBadKey
	}
	return v.unlockWith(func(s slot) ([]byte, error) {
		kek := kekRecovery(raw)
		defer wipe(kek)
		return unwrap(kek, s)
	}, "recovery")
}

// UnlockWithKey unlocks with a raw master key (from the OS keyring), after
// verifying it against the vault's check value.
func (v *Vault) UnlockWithKey(key []byte) error {
	if len(key) != 32 {
		return ErrBadKey
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	d, err := v.loadKeys()
	if err != nil {
		return err
	}
	if !checkOK(key, d.Check) {
		return ErrBadKey
	}
	wipe(v.key)
	v.key = append([]byte(nil), key...)
	return nil
}

// MasterKey returns a copy of the unlocked master key (for the keyring).
func (v *Vault) MasterKey() ([]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return nil, ErrLocked
	}
	return append([]byte(nil), v.key...), nil
}

// ChangePassphrase replaces the passphrase slot (needs the vault unlocked).
func (v *Vault) ChangePassphrase(newPass string) error {
	if err := ValidatePassphrase(newPass); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return ErrLocked
	}
	d, err := v.loadKeys()
	if err != nil {
		return err
	}
	ps, err := v.passphraseSlot(newPass, v.key)
	if err != nil {
		return err
	}
	out := d.Slots[:0:0]
	for _, s := range d.Slots {
		if s.Type != "passphrase" {
			out = append(out, s)
		}
	}
	d.Slots = append(out, ps)
	return v.saveKeys(d)
}

// RotateRecovery issues a new recovery key and invalidates the old one.
func (v *Vault) RotateRecovery() (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return "", ErrLocked
	}
	d, err := v.loadKeys()
	if err != nil {
		return "", err
	}
	rs, rk, err := recoverySlot(v.key)
	if err != nil {
		return "", err
	}
	out := d.Slots[:0:0]
	for _, s := range d.Slots {
		if s.Type != "recovery" {
			out = append(out, s)
		}
	}
	d.Slots = append(out, rs)
	return rk, v.saveKeys(d)
}

func (v *Vault) writeSealed(key []byte, name string, value []byte) error {
	g, err := gcm(key)
	if err != nil {
		return err
	}
	n := make([]byte, g.NonceSize())
	if _, err := rand.Read(n); err != nil {
		return err
	}
	blob := append([]byte(magic), n...)
	blob = g.Seal(blob, n, value, []byte("nomi-secret-v1:"+name))
	if err := os.MkdirAll(v.vaultDir(), 0o700); err != nil {
		return err
	}
	tmp := v.sealedPath("." + name + ".tmp")
	if err := os.WriteFile(tmp, blob, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, v.sealedPath(name))
}

func (v *Vault) readSealed(key []byte, name string) ([]byte, error) {
	b, err := os.ReadFile(v.sealedPath(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	g, err := gcm(key)
	if err != nil {
		return nil, err
	}
	if len(b) < len(magic)+g.NonceSize() || string(b[:len(magic)]) != magic {
		return nil, fmt.Errorf("sealed secret %s is corrupt", name)
	}
	n := b[len(magic) : len(magic)+g.NonceSize()]
	pt, err := g.Open(nil, n, b[len(magic)+g.NonceSize():], []byte("nomi-secret-v1:"+name))
	if err != nil {
		return nil, fmt.Errorf("sealed secret %s failed authentication (wrong key or tampered file)", name)
	}
	return pt, nil
}

func (v *Vault) sealedNames() ([]string, error) {
	des, err := os.ReadDir(v.vaultDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, de := range des {
		n := strings.TrimSuffix(de.Name(), sealedSuffix)
		if !de.IsDir() && n != de.Name() && NameRe.MatchString(n) {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out, nil
}

// Set encrypts and stores a secret.
func (v *Vault) Set(name string, value []byte) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	if err := ValidateValue(value); err != nil {
		return err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return ErrLocked
	}
	return v.writeSealed(v.key, name, value)
}

// Get decrypts a secret.
func (v *Vault) Get(name string) ([]byte, error) {
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return nil, ErrLocked
	}
	return v.readSealed(v.key, name)
}

// Exists reports whether a sealed secret is stored (works while locked).
func (v *Vault) Exists(name string) bool {
	if ValidateName(name) != nil {
		return false
	}
	_, err := os.Stat(v.sealedPath(name))
	return err == nil
}

// Delete removes a secret.
func (v *Vault) Delete(name string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	err := os.Remove(v.sealedPath(name))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// List returns metadata (names only; works while locked).
func (v *Vault) List() ([]Meta, error) {
	names, err := v.sealedNames()
	if err != nil {
		return nil, err
	}
	out := []Meta{}
	for _, n := range names {
		if fi, err := os.Stat(v.sealedPath(n)); err == nil {
			out = append(out, Meta{Name: n, UpdatedAt: fi.ModTime().UTC(), Bytes: int(fi.Size())})
		}
	}
	return out, nil
}

// All decrypts every secret (used to stage them for the egress proxy).
func (v *Vault) All() (map[string][]byte, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.key == nil {
		return nil, ErrLocked
	}
	names, err := v.sealedNames()
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, n := range names {
		b, err := v.readSealed(v.key, n)
		if err != nil {
			return nil, err
		}
		out[n] = b
	}
	return out, nil
}

func makeCheck(master []byte) (string, error) {
	g, err := gcm(master)
	if err != nil {
		return "", err
	}
	n := make([]byte, g.NonceSize())
	if _, err := rand.Read(n); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(g.Seal(n, n, []byte("nomi-check"), []byte("nomi-check-v1"))), nil
}

func checkOK(key []byte, chk string) bool {
	b, err := base64.StdEncoding.DecodeString(chk)
	g, gerr := gcm(key)
	if err != nil || gerr != nil || len(b) < g.NonceSize() {
		return false
	}
	pt, err := g.Open(nil, b[:g.NonceSize()], b[g.NonceSize():], []byte("nomi-check-v1"))
	return err == nil && string(pt) == "nomi-check"
}
