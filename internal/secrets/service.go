package secrets

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// Backend is what the daemon needs from secret storage.
type Backend interface {
	Set(name string, value []byte) error
	Get(name string) ([]byte, error)
	Exists(name string) bool
	Delete(name string) error
	List() ([]Meta, error)
}

// Status describes the storage state (no secret material).
type Status struct {
	Mode             string `json:"mode"`   // "sealed" (encrypted) or "plaintext" (legacy)
	Locked           bool   `json:"locked"` // sealed mode only
	KeyringAvailable bool   `json:"keyring_available"`
	KeyringEnabled   bool   `json:"keyring_enabled"`
	Count            int    `json:"count"`
}

// Service chooses between the encrypted vault and the legacy plaintext store
// and keeps a RAM-only plaintext copy for the egress proxy, which has to read
// secret values. StageDir must be on tmpfs; it is emptied when the vault locks
// and when the daemon stops. Nothing decrypted ever touches persistent disk.
type Service struct {
	Dir      string // ~/.nomi/secrets
	StageDir string // tmpfs directory the proxy reads (== Dir in legacy mode)
	Vault    *Vault
	Keyring  Keyring // may be nil
	// EnsureStage prepares StageDir; tests replace it (default: EnsureRAMDir).
	EnsureStage func(dir string) error

	mu sync.Mutex
}

// NewService builds the service for the secrets directory. In legacy mode
// (no vault) StageDir is ignored and the proxy reads Dir directly.
func NewService(dir, stageDir string, kr Keyring) *Service {
	return &Service{Dir: dir, StageDir: stageDir, Vault: OpenVault(dir), Keyring: kr, EnsureStage: EnsureRAMDir}
}

// ProxyDir is the directory the egress proxy mounts. It is always the staging
// directory, so turning on encryption later needs no proxy change.
func (s *Service) ProxyDir() string { return s.StageDir }

func (s *Service) legacy() Store { return Store{Dir: s.Dir} }

// Start unlocks from the OS keyring if enabled, then stages secrets.
func (s *Service) Start() error {
	if err := s.EnsureStage(s.StageDir); err != nil {
		return err
	}
	if !s.Vault.Initialized() {
		return s.restage() // legacy: mirror the plaintext store into RAM for the proxy
	}
	if s.Keyring != nil && s.Keyring.Available() {
		if k, err := s.Keyring.Get(); err == nil {
			if s.Vault.UnlockWithKey(k) == nil {
				_ = s.restage()
			}
			wipe(k)
		}
	}
	return nil
}

// Stop removes the staged plaintext.
func (s *Service) Stop() {
	s.wipeStage()
	_ = os.Remove(s.StageDir) // empty now; the parent is removed too if nothing else uses it
	_ = os.Remove(filepath.Dir(s.StageDir))
}

func (s *Service) wipeStage() {
	if s.StageDir == "" {
		return
	}
	des, _ := os.ReadDir(s.StageDir)
	for _, de := range des {
		shred(filepath.Join(s.StageDir, de.Name()))
	}
}

// restage makes StageDir mirror the vault exactly.
func (s *Service) restage() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.EnsureStage(s.StageDir); err != nil {
		return err
	}
	var all map[string][]byte
	var err error
	if s.Vault.Initialized() {
		all, err = s.Vault.All()
	} else {
		all, err = s.legacyAll()
	}
	if err != nil {
		return err
	}
	des, _ := os.ReadDir(s.StageDir)
	for _, de := range des {
		if _, keep := all[de.Name()]; !keep {
			shred(filepath.Join(s.StageDir, de.Name()))
		}
	}
	for n, v := range all {
		tmp := filepath.Join(s.StageDir, "."+n+".tmp")
		if err := os.WriteFile(tmp, v, 0o600); err != nil {
			return err
		}
		if err := os.Rename(tmp, filepath.Join(s.StageDir, n)); err != nil {
			return err
		}
		wipe(v)
	}
	return nil
}

func (s *Service) legacyAll() (map[string][]byte, error) {
	ms, err := s.legacy().List()
	if err != nil {
		return nil, err
	}
	out := map[string][]byte{}
	for _, m := range ms {
		b, err := s.legacy().Get(m.Name)
		if err != nil {
			return nil, err
		}
		out[m.Name] = b
	}
	return out, nil
}

func (s *Service) Status() Status {
	st := Status{Mode: "plaintext"}
	if s.Keyring != nil {
		st.KeyringAvailable = s.Keyring.Available()
		if st.KeyringAvailable {
			_, err := s.Keyring.Get()
			st.KeyringEnabled = err == nil
		}
	}
	if s.Vault.Initialized() {
		st.Mode, st.Locked = "sealed", s.Vault.Locked()
		if m, err := s.Vault.List(); err == nil {
			st.Count = len(m)
		}
	} else if m, err := s.legacy().List(); err == nil {
		st.Count = len(m)
	}
	return st
}

// Init creates the vault, sealing any existing plaintext secrets. It returns
// the recovery key (shown once) and the names that were migrated.
func (s *Service) Init(passphrase string) (string, []string, error) {
	rk, migrated, err := s.Vault.Init(passphrase)
	if err != nil {
		return "", nil, err
	}
	// Plaintext copy of the old store is gone; the proxy now reads StageDir.
	return rk, migrated, s.restage()
}

func (s *Service) Unlock(passphrase, recovery string) error {
	var err error
	if recovery != "" {
		err = s.Vault.UnlockRecovery(recovery)
	} else {
		err = s.Vault.UnlockPassphrase(passphrase)
	}
	if err != nil {
		return err
	}
	return s.restage()
}

func (s *Service) Lock() {
	s.Vault.Lock()
	s.wipeStage()
}

// SetKeyring stores (enable) or removes (disable) the master key in the OS keyring.
func (s *Service) SetKeyring(enable bool) error {
	if s.Keyring == nil || !s.Keyring.Available() {
		return errors.New("no usable OS keyring on this machine (the daemon will start locked; use `nomi unlock`)")
	}
	if !enable {
		return s.Keyring.Delete()
	}
	k, err := s.Vault.MasterKey()
	if err != nil {
		return err
	}
	defer wipe(k)
	return s.Keyring.Set(k)
}

func (s *Service) Set(name string, value []byte) error {
	if !s.Vault.Initialized() {
		if err := s.legacy().Set(name, value); err != nil {
			return err
		}
		return s.restage()
	}
	if err := s.Vault.Set(name, value); err != nil {
		return err
	}
	return s.restage()
}

func (s *Service) Get(name string) ([]byte, error) {
	if !s.Vault.Initialized() {
		return s.legacy().Get(name)
	}
	return s.Vault.Get(name)
}

func (s *Service) Exists(name string) bool {
	if !s.Vault.Initialized() {
		return s.legacy().Exists(name)
	}
	return s.Vault.Exists(name)
}

func (s *Service) Delete(name string) error {
	if !s.Vault.Initialized() {
		if err := s.legacy().Delete(name); err != nil {
			return err
		}
		return s.restage()
	}
	if err := s.Vault.Delete(name); err != nil {
		return err
	}
	if !s.Vault.Locked() {
		return s.restage()
	}
	return nil
}

func (s *Service) List() ([]Meta, error) {
	if !s.Vault.Initialized() {
		return s.legacy().List()
	}
	return s.Vault.List()
}

var _ Backend = (*Service)(nil)
var _ Backend = Store{}
