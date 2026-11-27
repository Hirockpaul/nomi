package api

import (
	"net/http"

	"github.com/Hirockpaul/nomi/internal/audit"
	"github.com/Hirockpaul/nomi/internal/backup"
)

// BackupRequest is the body of POST /api/v1/backups.
type BackupRequest struct {
	// NoFreeze skips pausing running computers (faster, but their files may
	// be captured mid-write).
	NoFreeze bool `json:"no_freeze"`
}

// BackupKey is returned ONCE by POST /api/v1/backups/init.
type BackupKey struct {
	PrivateKey string `json:"private_key"`
}

func (s *Server) registerBackupRoutes(mux *http.ServeMux) {
	svc := s.deps.Backup
	if svc == nil {
		return
	}
	mux.HandleFunc("GET /api/v1/backups", s.admin(func(w http.ResponseWriter, _ *http.Request) {
		st, err := svc.Status()
		respond(w, http.StatusOK, st, err)
	}))
	mux.HandleFunc("POST /api/v1/backups/init", s.admin(func(w http.ResponseWriter, _ *http.Request) {
		k, err := svc.InitKey()
		s.backupAudit("backup_init", err, "")
		if err != nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, BackupKey{PrivateKey: k})
	}))
	mux.HandleFunc("POST /api/v1/backups", s.admin(func(w http.ResponseWriter, r *http.Request) {
		var req BackupRequest
		if r.ContentLength > 0 && !decode(w, r, &req) {
			return
		}
		out, err := svc.Create(r.Context(), !req.NoFreeze)
		s.backupAudit("backup_create", err, out.Path)
		if err == backup.ErrNoKey {
			writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
			return
		}
		respond(w, http.StatusOK, out, err)
	}))
}

// backupAudit never records key material, only the outcome and the file name.
func (s *Server) backupAudit(action string, err error, detail string) {
	res := "allowed"
	if err != nil {
		res, detail = "error", err.Error()
	}
	_, _ = s.deps.Audit.Append(audit.Event{Actor: "admin", Action: action, Result: res, Detail: detail})
}
