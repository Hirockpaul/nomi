package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Hirockpaul/nomi/internal/runtime"
	"github.com/Hirockpaul/nomi/internal/storage"
)

var checkpointRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// Checkpoint is a restorable snapshot of an agent's computer and files.
type Checkpoint struct {
	ID         string    `json:"id"`
	Agent      string    `json:"agent"`
	Note       string    `json:"note,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
	WasRunning bool      `json:"was_running"`
	// Bytes is the size of the archived workspace and browser profile. The
	// computer's own disk snapshot is held by the runtime and not counted here.
	Bytes int64 `json:"archive_bytes"`
	// Browser says what of the browser profile the archive holds: "full",
	// "no_logins" (cookies, saved logins and site storage left out) or "none".
	// Empty means a checkpoint from before this setting: the full profile.
	Browser string `json:"browser,omitempty"`
}

// Browser profile modes for checkpoints (config: checkpoint_browser).
const (
	BrowserFull     = "full"
	BrowserNoLogins = "no_logins"
	BrowserNone     = "none"
)

// loginStores are Chromium profile entries that hold sessions, saved logins and
// per-site data. Any path element with one of these names is left out of a
// "no_logins" archive.
var loginStores = map[string]bool{
	"Cookies": true, "Cookies-journal": true, "Extension Cookies": true, "Extension Cookies-journal": true,
	"Login Data": true, "Login Data-journal": true, "Login Data For Account": true, "Login Data For Account-journal": true,
	"Web Data": true, "Web Data-journal": true, "Account Web Data": true, "Account Web Data-journal": true,
	"Affiliation Database": true, "Affiliation Database-journal": true,
	"Trust Tokens": true, "Trust Tokens-journal": true,
	"Sessions_Encrypted": true, "Sync Data": true,
	"Network":       true, // holds Cookies, Reporting and NEL, Trust Tokens, transport state
	"Local Storage": true, "Session Storage": true, "IndexedDB": true, "Sessions": true,
	"Service Worker": true, "File System": true, "databases": true, "WebStorage": true,
}

// isLoginStore reports whether a profile-relative path is login or per-site data.
func isLoginStore(rel string) bool {
	for _, part := range strings.Split(rel, "/") {
		if loginStores[part] {
			return true
		}
	}
	return false
}

// RollbackResult describes a completed rollback.
type RollbackResult struct {
	Agent Agent `json:"agent"`
	// Backup is the automatic checkpoint taken just before rolling back, if any.
	Backup *Checkpoint `json:"backup,omitempty"`
}

func (m *Manager) checkpointsDir(name string) string {
	return filepath.Join(m.dataDir, "checkpoints", name)
}

func (m *Manager) checkpointDir(name, id string) string {
	return filepath.Join(m.checkpointsDir(name), id)
}

// ValidateCheckpointID checks a checkpoint id.
func ValidateCheckpointID(id string) error {
	if !checkpointRe.MatchString(id) {
		return fmt.Errorf("%w: checkpoint name must match %s", ErrInvalid, checkpointRe)
	}
	return nil
}

func (m *Manager) loadCheckpoint(name, id string) (Checkpoint, error) {
	var cp Checkpoint
	b, err := os.ReadFile(filepath.Join(m.checkpointDir(name, id), "meta.json"))
	if errors.Is(err, os.ErrNotExist) {
		return cp, ErrCheckpointNotFound
	}
	if err != nil {
		return cp, err
	}
	if err := json.Unmarshal(b, &cp); err != nil {
		return cp, fmt.Errorf("checkpoint %s is corrupt: %w", id, err)
	}
	return cp, nil
}

func (m *Manager) listCheckpoints(name string) ([]Checkpoint, error) {
	des, err := os.ReadDir(m.checkpointsDir(name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var cps []Checkpoint
	for _, de := range des {
		if !de.IsDir() {
			continue
		}
		if cp, err := m.loadCheckpoint(name, de.Name()); err == nil {
			cps = append(cps, cp)
		}
	}
	sort.Slice(cps, func(i, j int) bool { return cps[i].CreatedAt.Before(cps[j].CreatedAt) })
	return cps, nil
}

// ListCheckpoints returns an agent's checkpoints, oldest first.
func (m *Manager) ListCheckpoints(ctx context.Context, name string) ([]Checkpoint, error) {
	if err := ValidateName(name); err != nil {
		return nil, err
	}
	if _, err := m.rt.Inspect(ctx, name); err != nil && !errors.Is(err, runtime.ErrNotFound) {
		return nil, err
	}
	cps, err := m.listCheckpoints(name)
	if cps == nil {
		cps = []Checkpoint{}
	}
	return cps, err
}

// Checkpoint snapshots the computer's disk and archives its workspace and
// browser profile. A running computer is frozen for the duration so all parts
// are consistent with each other. id may be empty (one is generated).
func (m *Manager) Checkpoint(ctx context.Context, name, id, note string) (Checkpoint, error) {
	if err := ValidateName(name); err != nil {
		return Checkpoint{}, err
	}
	if id != "" {
		if err := ValidateCheckpointID(id); err != nil {
			return Checkpoint{}, err
		}
	}
	defer m.lock(name)()
	return m.checkpointLocked(ctx, name, id, note)
}

func (m *Manager) checkpointLocked(ctx context.Context, name, id, note string) (cp Checkpoint, err error) {
	if id == "" {
		id = "cp-" + time.Now().UTC().Format("20060102-150405")
	}
	c, err := m.rt.Inspect(ctx, name)
	if err != nil {
		return cp, err
	}
	final := m.checkpointDir(name, id)
	if _, err := os.Stat(final); err == nil {
		return cp, fmt.Errorf("%w: %q", ErrCheckpointExists, id)
	}
	partial := final + ".partial"
	if err := os.RemoveAll(partial); err != nil {
		return cp, err
	}
	if err := os.MkdirAll(partial, 0o700); err != nil {
		return cp, err
	}
	snapshotted := false
	defer func() {
		if err != nil {
			os.RemoveAll(partial)
			if snapshotted {
				_ = m.rt.DeleteSnapshot(context.WithoutCancel(ctx), name, id)
			}
		}
	}()

	running := c.State == runtime.StateRunning
	if running {
		if err := m.rt.Pause(ctx, name); err != nil {
			return cp, err
		}
		// Always unfreeze, even if the request context was cancelled.
		defer func() {
			if rerr := m.rt.Resume(context.WithoutCancel(ctx), name); rerr != nil && err == nil {
				err = fmt.Errorf("checkpoint saved but unfreezing the computer failed: %w", rerr)
			}
		}()
	}

	ws, br := m.dirs(name)
	var total int64
	browserMode := m.browserMode()
	hostVolumes := m.rt.Capabilities().HostVolumes
	if hostVolumes {
		n, aerr := storage.Archive(ws, filepath.Join(partial, "workspace.tar.gz"))
		if aerr != nil {
			return cp, fmt.Errorf("archive workspace.tar.gz: %w", aerr)
		}
		total += n
		switch browserMode {
		case BrowserNone:
		default:
			var skip func(string) bool
			if browserMode == BrowserNoLogins {
				skip = isLoginStore
			}
			n, aerr := storage.ArchiveFiltered(br, filepath.Join(partial, "browser.tar.gz"), skip)
			if aerr != nil {
				return cp, fmt.Errorf("archive browser.tar.gz: %w", aerr)
			}
			total += n
		}
	}
	if err := m.rt.Snapshot(ctx, name, id); err != nil {
		return cp, err
	}
	snapshotted = true

	cp = Checkpoint{ID: id, Agent: name, Note: note, CreatedAt: time.Now().UTC(), WasRunning: running, Bytes: total}
	if hostVolumes {
		cp.Browser = browserMode
	}
	b, _ := json.MarshalIndent(cp, "", "  ")
	if err := os.WriteFile(filepath.Join(partial, "meta.json"), b, 0o600); err != nil {
		return cp, err
	}
	if err := os.Rename(partial, final); err != nil {
		return cp, err
	}
	return cp, nil
}

// DeleteCheckpoint removes a checkpoint's archives and disk snapshot.
func (m *Manager) DeleteCheckpoint(ctx context.Context, name, id string) error {
	if err := ValidateName(name); err != nil {
		return err
	}
	if err := ValidateCheckpointID(id); err != nil {
		return err
	}
	defer m.lock(name)()
	if _, err := m.loadCheckpoint(name, id); err != nil {
		return err
	}
	if err := m.rt.DeleteSnapshot(ctx, name, id); err != nil && !errors.Is(err, runtime.ErrNoSnapshot) {
		return err
	}
	return os.RemoveAll(m.checkpointDir(name, id))
}

// Rollback restores the computer's disk, workspace and browser profile to a
// checkpoint. Unless noBackup is set, it first takes an automatic checkpoint
// of the current state so the rollback itself can be undone.
func (m *Manager) Rollback(ctx context.Context, name, id string, noBackup bool) (RollbackResult, error) {
	var res RollbackResult
	if err := ValidateName(name); err != nil {
		return res, err
	}
	if err := ValidateCheckpointID(id); err != nil {
		return res, err
	}
	defer m.lock(name)()

	cpMeta, err := m.loadCheckpoint(name, id)
	if err != nil {
		return res, err
	}
	dir := m.checkpointDir(name, id)
	if ok, err := m.rt.SnapshotExists(ctx, name, id); err != nil {
		return res, err
	} else if !ok {
		return res, fmt.Errorf("%w: the disk snapshot for %q is missing from the runtime", ErrCheckpointNotFound, id)
	}

	// Validate and stage everything BEFORE touching live state.
	ws, br := m.dirs(name)
	hostVolumes := m.rt.Capabilities().HostVolumes
	var stagedWS, stagedBR *storage.Staged
	abort := func() {}
	if hostVolumes {
		var err error
		stagedWS, err = storage.Stage(filepath.Join(dir, "workspace.tar.gz"), ws)
		if err != nil {
			return res, fmt.Errorf("checkpoint %q is unusable: %w", id, err)
		}
		if cpMeta.Browser != BrowserNone { // "none": the live browser profile is left as it is
			stagedBR, err = storage.Stage(filepath.Join(dir, "browser.tar.gz"), br)
			if err != nil {
				stagedWS.Abort()
				return res, fmt.Errorf("checkpoint %q is unusable: %w", id, err)
			}
		}
		abort = func() {
			stagedWS.Abort()
			if stagedBR != nil {
				stagedBR.Abort()
			}
		}
	}

	c, err := m.rt.Inspect(ctx, name)
	exists := err == nil
	if err != nil && !errors.Is(err, runtime.ErrNotFound) {
		abort()
		return res, err
	}
	wasRunning := exists && c.State == runtime.StateRunning

	if !noBackup && exists {
		b, err := m.checkpointLocked(ctx, name, "pre-rollback-"+time.Now().UTC().Format("20060102-150405"),
			"automatic backup before rolling back to "+id)
		if err != nil {
			abort()
			return res, fmt.Errorf("could not take the safety backup (nothing was changed; use --no-backup to skip): %w", err)
		}
		res.Backup = &b
	}
	recovery := ""
	if res.Backup != nil {
		recovery = fmt.Sprintf("; the previous state is saved as checkpoint %q", res.Backup.ID)
	}

	if wasRunning {
		if err := m.rt.Stop(ctx, name); err != nil {
			abort()
			return res, err
		}
	}
	if hostVolumes {
		if err := stagedWS.Commit(); err != nil {
			abort()
			return res, fmt.Errorf("restore workspace: %w%s", err, recovery)
		}
		if stagedBR != nil {
			if err := stagedBR.Commit(); err != nil {
				return res, fmt.Errorf("restore browser profile: %w%s", err, recovery)
			}
		}
	}
	port, caFile, err := m.prepareNetwork(ctx, name)
	if err != nil {
		return res, fmt.Errorf("network setup: %w%s", err, recovery)
	}
	spec := runtime.Spec{Name: name, Image: m.image, WorkspaceDir: ws, BrowserDir: br, ProxyPort: port, CAFile: caFile}
	if err := m.rt.Restore(ctx, spec, id); err != nil {
		return res, fmt.Errorf("restore computer: %w (files were restored, the computer was not)%s", err, recovery)
	}
	if wasRunning {
		if _, err := m.startLocked(ctx, name); err != nil {
			return res, fmt.Errorf("rolled back, but the computer did not start: %w", err)
		}
	}
	a, err := m.Get(ctx, name)
	res.Agent = a
	return res, err
}
