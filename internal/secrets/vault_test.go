package secrets

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const pass = "correct horse battery"

func newSvc(t *testing.T, kr Keyring) (*Service, string, string) {
	t.Helper()
	root := t.TempDir()
	dir, stage := filepath.Join(root, "secrets"), filepath.Join(root, "ram")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	s := NewService(dir, stage, kr)
	s.EnsureStage = plainDir
	s.Vault.Time, s.Vault.Memory, s.Vault.Threads = 1, 8, 1
	return s, dir, stage
}

// everything under root, as one blob (to prove a value is nowhere on disk)
func diskContents(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			c, _ := os.ReadFile(p)
			b.WriteString(p + "\n")
			b.Write(c)
		}
		return nil
	})
	return b.String()
}

func TestSealedValuesAreNeverOnDiskInThePersistentDirectory(t *testing.T) {
	s, dir, _ := newSvc(t, nil)
	rk, _, err := s.Init(pass)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Set("API_KEY", []byte("super-secret-value-123")); err != nil {
		t.Fatal(err)
	}
	all := diskContents(t, dir)
	for _, bad := range []string{"super-secret-value-123", pass, rk, strings.TrimPrefix(rk, "NRK-")} {
		if strings.Contains(all, bad) {
			t.Fatalf("%q found in the persistent secrets directory", bad)
		}
	}
	got, err := s.Get("API_KEY")
	if err != nil || string(got) != "super-secret-value-123" {
		t.Fatalf("roundtrip: %q %v", got, err)
	}
	for _, p := range []string{filepath.Join(dir, "keys.json"), filepath.Join(dir, "vault", "API_KEY.sealed")} {
		if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode %v", p, fi.Mode())
		}
	}
}

func TestLockingWipesTheStagedCopyAndBlocksReads(t *testing.T) {
	s, _, stage := newSvc(t, nil)
	s.Init(pass)
	s.Set("A_KEY", []byte("aaaa-value"))
	if b, err := os.ReadFile(filepath.Join(stage, "A_KEY")); err != nil || string(b) != "aaaa-value" {
		t.Fatalf("the proxy needs the value in the staging dir: %v", err)
	}
	s.Lock()
	if des, _ := os.ReadDir(stage); len(des) != 0 {
		t.Fatalf("staged plaintext left after lock: %v", des)
	}
	if _, err := s.Get("A_KEY"); !errors.Is(err, ErrLocked) {
		t.Fatalf("get while locked: %v", err)
	}
	if err := s.Set("B_KEY", []byte("x1")); !errors.Is(err, ErrLocked) {
		t.Fatalf("set while locked: %v", err)
	}
	// names stay visible so policy checks keep working
	if !s.Exists("A_KEY") {
		t.Fatal("Exists must work while locked")
	}
	if err := s.Unlock(pass, ""); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(stage, "A_KEY")); string(b) != "aaaa-value" {
		t.Fatal("not restaged after unlock")
	}
	s.Delete("A_KEY")
	if _, err := os.Stat(filepath.Join(stage, "A_KEY")); err == nil {
		t.Fatal("deleted secret still staged")
	}
	s.Stop()
}

func TestWrongPassphraseAndRecoveryKey(t *testing.T) {
	s, _, _ := newSvc(t, nil)
	rk, _, _ := s.Init(pass)
	s.Set("A_KEY", []byte("v-value"))
	s.Lock()
	if err := s.Unlock("not the right one!!", ""); !errors.Is(err, ErrBadKey) {
		t.Fatalf("wrong passphrase: %v", err)
	}
	if err := s.Unlock("", "NRK-AAAA-AAAA"); !errors.Is(err, ErrBadKey) {
		t.Fatalf("garbage recovery key: %v", err)
	}
	if !s.Vault.Locked() {
		t.Fatal("still locked expected")
	}
	// the recovery key works, in any spacing/case
	if err := s.Unlock("", strings.ToLower(strings.ReplaceAll(rk, "-", " "))); err != nil {
		t.Fatalf("recovery key: %v", err)
	}
	if b, _ := s.Get("A_KEY"); string(b) != "v-value" {
		t.Fatal("wrong data after recovery unlock")
	}
}

func TestUnlockAttemptsAreThrottled(t *testing.T) {
	s, _, _ := newSvc(t, nil)
	s.Init(pass)
	s.Lock()
	now := time.Now()
	s.Vault.Now = func() time.Time { return now }
	for i := 0; i < 5; i++ {
		s.Unlock("wrong wrong wrong", "")
	}
	if err := s.Unlock(pass, ""); !errors.Is(err, ErrThrottled) {
		t.Fatalf("correct passphrase after 5 failures should still be throttled: %v", err)
	}
	now = now.Add(61 * time.Second)
	if err := s.Unlock(pass, ""); err != nil {
		t.Fatalf("after the window: %v", err)
	}
}

func TestSealedFilesAreBoundToTheirNameAndDetectTampering(t *testing.T) {
	s, dir, _ := newSvc(t, nil)
	s.Init(pass)
	s.Set("A_KEY", []byte("value-a"))
	s.Set("B_KEY", []byte("value-b"))
	v := filepath.Join(dir, "vault")

	// swapping one sealed file for another must not decrypt
	a, _ := os.ReadFile(filepath.Join(v, "A_KEY.sealed"))
	os.WriteFile(filepath.Join(v, "B_KEY.sealed"), a, 0o600)
	if b, err := s.Get("B_KEY"); err == nil {
		t.Fatalf("a sealed file moved to another name decrypted to %q", b)
	}

	// flipping any bit is detected
	s.Set("B_KEY", []byte("value-b"))
	raw, _ := os.ReadFile(filepath.Join(v, "B_KEY.sealed"))
	raw[len(raw)-1] ^= 1
	os.WriteFile(filepath.Join(v, "B_KEY.sealed"), raw, 0o600)
	if _, err := s.Get("B_KEY"); err == nil {
		t.Fatal("tampered ciphertext accepted")
	}
	// a fresh nonce each time: same value twice gives different files
	s.Set("C_KEY", []byte("same"))
	c1, _ := os.ReadFile(filepath.Join(v, "C_KEY.sealed"))
	s.Set("C_KEY", []byte("same"))
	c2, _ := os.ReadFile(filepath.Join(v, "C_KEY.sealed"))
	if bytes.Equal(c1, c2) {
		t.Fatal("nonce reused")
	}
}

func TestMigrationSealsPlaintextAndRemovesIt(t *testing.T) {
	s, dir, _ := newSvc(t, nil)
	// legacy mode first
	if err := s.Set("OLD_TOKEN", []byte("legacy-plain-value")); err != nil {
		t.Fatal(err)
	}
	if s.Status().Mode != "plaintext" || s.ProxyDir() == dir {
		t.Fatal("legacy mode expected")
	}
	_, migrated, err := s.Init(pass)
	if err != nil || len(migrated) != 1 || migrated[0] != "OLD_TOKEN" {
		t.Fatalf("init: %v %v", migrated, err)
	}
	if strings.Contains(diskContents(t, dir), "legacy-plain-value") {
		t.Fatal("plaintext survived the migration")
	}
	if _, err := os.Stat(filepath.Join(dir, "OLD_TOKEN")); err == nil {
		t.Fatal("legacy file still present")
	}
	if b, _ := s.Get("OLD_TOKEN"); string(b) != "legacy-plain-value" {
		t.Fatal("value lost in migration")
	}
	if s.Status().Mode != "sealed" {
		t.Fatal("sealed mode expected")
	}
	if b, _ := os.ReadFile(filepath.Join(s.ProxyDir(), "OLD_TOKEN")); string(b) != "legacy-plain-value" {
		t.Fatal("the proxy staging dir must carry the migrated secret")
	}
	if _, _, err := s.Init(pass); !errors.Is(err, ErrAlreadyInitialized) {
		t.Fatalf("second init: %v", err)
	}
}

func TestPassphraseChangeAndRecoveryRotation(t *testing.T) {
	s, _, _ := newSvc(t, nil)
	rk1, _, _ := s.Init(pass)
	s.Set("A_KEY", []byte("v-value"))
	if err := s.Vault.ChangePassphrase("a brand new passphrase"); err != nil {
		t.Fatal(err)
	}
	rk2, err := s.Vault.RotateRecovery()
	if err != nil {
		t.Fatal(err)
	}
	s.Lock()
	if s.Unlock(pass, "") == nil {
		t.Fatal("old passphrase still works")
	}
	if s.Unlock("", rk1) == nil {
		t.Fatal("old recovery key still works")
	}
	if err := s.Unlock("a brand new passphrase", ""); err != nil {
		t.Fatal(err)
	}
	s.Lock()
	if err := s.Unlock("", rk2); err != nil {
		t.Fatal(err)
	}
	if b, _ := s.Get("A_KEY"); string(b) != "v-value" {
		t.Fatal("data lost")
	}
	if s.Vault.ChangePassphrase("short") == nil {
		t.Fatal("weak passphrase accepted")
	}
}

type fakeKR struct {
	key   []byte
	avail bool
}

func (f *fakeKR) Available() bool { return f.avail }
func (f *fakeKR) Get() ([]byte, error) {
	if f.key == nil {
		return nil, ErrNoKeyEntry
	}
	return f.key, nil
}
func (f *fakeKR) Set(k []byte) error { f.key = append([]byte(nil), k...); return nil }
func (f *fakeKR) Delete() error      { f.key = nil; return nil }

func TestKeyringAutoUnlockIsOptionalAndVerified(t *testing.T) {
	kr := &fakeKR{avail: true}
	s, dir, stage := newSvc(t, kr)
	s.Init(pass)
	s.Set("A_KEY", []byte("v-value"))
	if err := s.SetKeyring(true); err != nil {
		t.Fatal(err)
	}
	if !s.Status().KeyringEnabled {
		t.Fatal("status should show the keyring in use")
	}

	// a new daemon process starts unlocked from the keyring
	s2 := NewService(dir, stage, kr)
	s2.EnsureStage = plainDir
	s2.Start()
	if s2.Vault.Locked() {
		t.Fatal("expected auto-unlock")
	}
	if b, _ := s2.Get("A_KEY"); string(b) != "v-value" {
		t.Fatal("wrong value after auto-unlock")
	}

	// a wrong key in the keyring must not unlock (or poison the vault)
	kr.key = bytes.Repeat([]byte{7}, 32)
	s3 := NewService(dir, stage, kr)
	s3.EnsureStage = plainDir
	s3.Start()
	if !s3.Vault.Locked() {
		t.Fatal("wrong keyring key must leave the vault locked")
	}

	// no keyring: starts locked, with a clear error to enable it
	s4, _, _ := newSvc(t, &fakeKR{avail: false})
	s4.Init(pass)
	if err := s4.SetKeyring(true); err == nil {
		t.Fatal("enabling an unavailable keyring must fail")
	}
}

func TestKeysFileHoldsNoUsableKeyMaterialInTheClear(t *testing.T) {
	s, dir, _ := newSvc(t, nil)
	s.Init(pass)
	master, _ := s.Vault.MasterKey()
	kf, _ := os.ReadFile(filepath.Join(dir, "keys.json"))
	for _, enc := range [][]byte{master, []byte(hexOf(master))} {
		if bytes.Contains(kf, enc) {
			t.Fatal("raw master key in keys.json")
		}
	}
}

func hexOf(b []byte) string {
	const h = "0123456789abcdef"
	var o []byte
	for _, c := range b {
		o = append(o, h[c>>4], h[c&15])
	}
	return string(o)
}

func plainDir(d string) error { return os.MkdirAll(d, 0o700) }
