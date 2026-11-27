package api

import (
	"errors"
	"net/http"

	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/secrets"
)

// Vault administration. All routes are administrator-only: an agent credential
// is refused before the handler runs, and none of these responses ever carries
// a secret value or the master key. The recovery key appears once, in the
// response to init / rotate, and is not stored or logged.

// VaultInit is the body of POST /api/v1/secrets/init.
type VaultInit struct {
	Passphrase string `json:"passphrase"`
}

// VaultInitResult is returned once by init.
type VaultInitResult struct {
	RecoveryKey string   `json:"recovery_key"`
	Migrated    []string `json:"migrated"`
}

// VaultUnlock is the body of POST /api/v1/secrets/unlock (one of the two).
type VaultUnlock struct {
	Passphrase  string `json:"passphrase,omitempty"`
	RecoveryKey string `json:"recovery_key,omitempty"`
}

func (s *Server) service() (*secrets.Service, bool) {
	svc, ok := s.deps.Secrets.(*secrets.Service)
	return svc, ok
}

func (s *Server) registerVaultRoutes(mux *http.ServeMux) {
	h := func(f func(w http.ResponseWriter, r *http.Request, svc *secrets.Service)) http.HandlerFunc {
		return s.admin(func(w http.ResponseWriter, r *http.Request) {
			svc, ok := s.service()
			if !ok {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "secret vault is not available in this daemon"})
				return
			}
			f(w, r, svc)
		})
	}
	mux.HandleFunc("GET /api/v1/secrets/status", h(func(w http.ResponseWriter, _ *http.Request, svc *secrets.Service) {
		writeJSON(w, http.StatusOK, svc.Status())
	}))
	mux.HandleFunc("POST /api/v1/secrets/init", h(func(w http.ResponseWriter, r *http.Request, svc *secrets.Service) {
		var in VaultInit
		if !decode(w, r, &in) {
			return
		}
		rk, migrated, err := svc.Init(in.Passphrase)
		s.vaultAudit("secret_vault_init", err, len(migrated))
		if migrated == nil {
			migrated = []string{}
		}
		respond(w, http.StatusOK, VaultInitResult{RecoveryKey: rk, Migrated: migrated}, err)
	}))
	mux.HandleFunc("POST /api/v1/secrets/unlock", h(func(w http.ResponseWriter, r *http.Request, svc *secrets.Service) {
		var in VaultUnlock
		if !decode(w, r, &in) {
			return
		}
		err := svc.Unlock(in.Passphrase, in.RecoveryKey)
		s.vaultAudit("secret_vault_unlock", err, 0)
		respond(w, http.StatusOK, svc.Status(), err)
	}))
	mux.HandleFunc("POST /api/v1/secrets/lock", h(func(w http.ResponseWriter, _ *http.Request, svc *secrets.Service) {
		svc.Lock()
		s.vaultAudit("secret_vault_lock", nil, 0)
		writeJSON(w, http.StatusOK, svc.Status())
	}))
	mux.HandleFunc("POST /api/v1/secrets/keyring", h(func(w http.ResponseWriter, r *http.Request, svc *secrets.Service) {
		var in struct {
			Enable bool `json:"enable"`
		}
		if !decode(w, r, &in) {
			return
		}
		err := svc.SetKeyring(in.Enable)
		s.vaultAudit("secret_vault_keyring", err, 0)
		if err != nil && !errors.Is(err, secrets.ErrLocked) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		respond(w, http.StatusOK, svc.Status(), err)
	}))
	mux.HandleFunc("POST /api/v1/secrets/passphrase", h(func(w http.ResponseWriter, r *http.Request, svc *secrets.Service) {
		var in VaultInit
		if !decode(w, r, &in) {
			return
		}
		err := svc.Vault.ChangePassphrase(in.Passphrase)
		s.vaultAudit("secret_vault_passphrase", err, 0)
		respond(w, http.StatusOK, map[string]bool{"ok": true}, err)
	}))
	mux.HandleFunc("POST /api/v1/secrets/recovery", h(func(w http.ResponseWriter, _ *http.Request, svc *secrets.Service) {
		rk, err := svc.Vault.RotateRecovery()
		s.vaultAudit("secret_vault_recovery_rotate", err, 0)
		respond(w, http.StatusOK, VaultInitResult{RecoveryKey: rk, Migrated: []string{}}, err)
	}))
}

// vaultAudit records the action and its outcome. Never the keys or passphrases.
func (s *Server) vaultAudit(action string, err error, n int) {
	res, detail := "allowed", ""
	if err != nil {
		res, detail = "denied", err.Error()
	} else if n > 0 {
		detail = "sealed existing plaintext secrets: " + itoa(n)
	}
	_, _ = s.deps.Audit.Append(audit.Event{Actor: "admin", Action: action, Result: res, Detail: detail})
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}
