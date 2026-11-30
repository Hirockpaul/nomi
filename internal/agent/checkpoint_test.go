package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Hirockpaul/nomi/internal/runtime"
)

// recRT is a fake runtime that records calls and keeps snapshots in memory.
type recRT struct {
	runtime.Runtime
	state     runtime.State
	exists    bool
	snaps     map[string]bool
	calls     []string
	failSnap  bool
	failStart bool
	// noHostVolumes models a microVM runtime whose data lives on its own disks.
	noHostVolumes bool
}

func newRec(state runtime.State) *recRT {
	return &recRT{state: state, exists: true, snaps: map[string]bool{}}
}

func (r *recRT) rec(s string) { r.calls = append(r.calls, s) }
func (r *recRT) Inspect(_ context.Context, n string) (runtime.Computer, error) {
	if !r.exists {
		return runtime.Computer{}, runtime.ErrNotFound
	}
	return runtime.Computer{Name: n, State: r.state}, nil
}
func (r *recRT) Pause(context.Context, string) error  { r.rec("pause"); return nil }
func (r *recRT) Resume(context.Context, string) error { r.rec("resume"); return nil }
func (r *recRT) Snapshot(_ context.Context, _, id string) error {
	r.rec("snapshot:" + id)
	if r.failSnap {
		return errors.New("commit failed")
	}
	r.snaps[id] = true
	return nil
}
func (r *recRT) SnapshotExists(_ context.Context, _, id string) (bool, error) {
	return r.snaps[id], nil
}
func (r *recRT) DeleteSnapshot(_ context.Context, _, id string) error {
	r.rec("delsnap:" + id)
	delete(r.snaps, id)
	return nil
}
func (r *recRT) Stop(context.Context, string) error {
	r.rec("stop")
	r.state = runtime.StateStopped
	return nil
}
func (r *recRT) Start(context.Context, string) error {
	r.rec("start")
	if r.failStart {
		return errors.New("start failed")
	}
	r.state = runtime.StateRunning
	r.exists = true
	return nil
}
func (r *recRT) Restore(_ context.Context, _ runtime.Spec, id string) error {
	r.rec("restore:" + id)
	r.exists, r.state = true, runtime.StateStopped
	return nil
}
func (r *recRT) Delete(context.Context, string) error { r.rec("delete"); r.exists = false; return nil }
func (r *recRT) Call(context.Context, string, string, []byte) ([]byte, error) {
	return []byte(`{"ok":true}`), nil
}

func setup(t *testing.T, state runtime.State) (*Manager, *recRT, string, string) {
	rt := newRec(state)
	dir := t.TempDir()
	m := NewManager(rt, "fake", dir, "img")
	ws, br := m.dirs("a")
	os.MkdirAll(ws, 0o700)
	os.MkdirAll(br, 0o700)
	return m, rt, ws, br
}

func put(t *testing.T, p, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o700)
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

func get(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		return "<missing>"
	}
	return string(b)
}

func TestCheckpointFreezesThenResumes(t *testing.T) {
	m, rt, ws, _ := setup(t, runtime.StateRunning)
	put(t, filepath.Join(ws, "f"), "v1")
	cp, err := m.Checkpoint(context.Background(), "a", "first", "note")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rt.calls, ","); got != "pause,snapshot:first,resume" {
		t.Fatalf("calls: %s", got)
	}
	if !cp.WasRunning || cp.Note != "note" || cp.Bytes == 0 {
		t.Fatalf("%+v", cp)
	}
	cps, _ := m.ListCheckpoints(context.Background(), "a")
	if len(cps) != 1 || cps[0].ID != "first" {
		t.Fatalf("%+v", cps)
	}
}

func TestCheckpointStoppedDoesNotPause(t *testing.T) {
	m, rt, _, _ := setup(t, runtime.StateStopped)
	if _, err := m.Checkpoint(context.Background(), "a", "", ""); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(rt.calls, ","), "pause") {
		t.Fatalf("calls: %v", rt.calls)
	}
}

func TestCheckpointFailureResumesAndCleansUp(t *testing.T) {
	m, rt, _, _ := setup(t, runtime.StateRunning)
	rt.failSnap = true
	if _, err := m.Checkpoint(context.Background(), "a", "bad", ""); err == nil {
		t.Fatal("expected error")
	}
	if rt.calls[len(rt.calls)-1] != "resume" {
		t.Fatalf("computer left frozen: %v", rt.calls)
	}
	entries, _ := os.ReadDir(m.checkpointsDir("a"))
	if len(entries) != 0 {
		t.Fatalf("partial checkpoint left behind: %v", entries)
	}
	if cps, _ := m.ListCheckpoints(context.Background(), "a"); len(cps) != 0 {
		t.Fatalf("failed checkpoint listed: %v", cps)
	}
}

func TestCheckpointValidationAndDuplicates(t *testing.T) {
	m, _, _, _ := setup(t, runtime.StateStopped)
	ctx := context.Background()
	for _, bad := range []string{"../x", "A", "a b", "-x", strings.Repeat("a", 40)} {
		if _, err := m.Checkpoint(ctx, "a", bad, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q should be invalid, got %v", bad, err)
		}
	}
	if _, err := m.Checkpoint(ctx, "a", "dup", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Checkpoint(ctx, "a", "dup", ""); !errors.Is(err, ErrCheckpointExists) {
		t.Fatalf("got %v", err)
	}
	if err := m.DeleteCheckpoint(ctx, "a", "nope"); !errors.Is(err, ErrCheckpointNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestRollbackRestoresFilesAndTakesBackup(t *testing.T) {
	m, rt, ws, br := setup(t, runtime.StateRunning)
	ctx := context.Background()
	put(t, filepath.Join(ws, "keep.txt"), "original")
	put(t, filepath.Join(br, "profile"), "p1")
	if _, err := m.Checkpoint(ctx, "a", "good", ""); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(ws, "keep.txt"), "DAMAGED")
	put(t, filepath.Join(ws, "extra.txt"), "new")
	os.Remove(filepath.Join(br, "profile"))
	rt.calls = nil

	res, err := m.Rollback(ctx, "a", "good", false)
	if err != nil {
		t.Fatal(err)
	}
	if get(t, filepath.Join(ws, "keep.txt")) != "original" || get(t, filepath.Join(ws, "extra.txt")) != "<missing>" || get(t, filepath.Join(br, "profile")) != "p1" {
		t.Fatal("files not restored")
	}
	if res.Backup == nil || !strings.HasPrefix(res.Backup.ID, "pre-rollback-") {
		t.Fatalf("backup: %+v", res.Backup)
	}
	want := []string{"pause", "snapshot:" + res.Backup.ID, "resume", "stop", "restore:good", "start"}
	if got := strings.Join(rt.calls, ","); got != strings.Join(want, ",") {
		t.Fatalf("calls:\n got %s\nwant %s", got, strings.Join(want, ","))
	}
	if res.Agent.State != runtime.StateRunning {
		t.Fatalf("state %v", res.Agent.State)
	}

	// The rollback itself can be undone: the backup holds the damaged state.
	if _, err := m.Rollback(ctx, "a", res.Backup.ID, true); err != nil {
		t.Fatal(err)
	}
	if get(t, filepath.Join(ws, "keep.txt")) != "DAMAGED" || get(t, filepath.Join(ws, "extra.txt")) != "new" {
		t.Fatal("undoing the rollback did not restore the damaged state")
	}
}

func TestRollbackStoppedStaysStopped(t *testing.T) {
	m, rt, ws, _ := setup(t, runtime.StateStopped)
	put(t, filepath.Join(ws, "f"), "1")
	m.Checkpoint(context.Background(), "a", "c", "")
	put(t, filepath.Join(ws, "f"), "2")
	rt.calls = nil
	res, err := m.Rollback(context.Background(), "a", "c", true)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rt.calls, ","); got != "restore:c" {
		t.Fatalf("calls: %s", got)
	}
	if res.Agent.State != runtime.StateStopped || get(t, filepath.Join(ws, "f")) != "1" {
		t.Fatalf("%+v", res.Agent)
	}
}

func TestRollbackFailsSafelyWithoutTouchingState(t *testing.T) {
	m, rt, ws, _ := setup(t, runtime.StateRunning)
	ctx := context.Background()
	put(t, filepath.Join(ws, "f"), "1")
	m.Checkpoint(ctx, "a", "c", "")
	put(t, filepath.Join(ws, "f"), "2")

	// missing checkpoint
	if _, err := m.Rollback(ctx, "a", "ghost", false); !errors.Is(err, ErrCheckpointNotFound) {
		t.Fatalf("got %v", err)
	}
	// runtime lost the disk snapshot
	delete(rt.snaps, "c")
	rt.calls = nil
	if _, err := m.Rollback(ctx, "a", "c", false); !errors.Is(err, ErrCheckpointNotFound) {
		t.Fatalf("got %v", err)
	}
	// corrupt archive
	rt.snaps["c"] = true
	os.WriteFile(filepath.Join(m.checkpointDir("a", "c"), "workspace.tar.gz"), []byte("junk"), 0o600)
	if _, err := m.Rollback(ctx, "a", "c", false); err == nil {
		t.Fatal("expected error for corrupt archive")
	}
	if len(rt.calls) != 0 {
		t.Fatalf("runtime was touched before validation finished: %v", rt.calls)
	}
	if get(t, filepath.Join(ws, "f")) != "2" || rt.state != runtime.StateRunning {
		t.Fatal("live state modified by a failed rollback")
	}
}

func TestDeletePurgeRemovesCheckpoints(t *testing.T) {
	m, rt, _, _ := setup(t, runtime.StateStopped)
	ctx := context.Background()
	m.Checkpoint(ctx, "a", "one", "")
	// plain delete keeps checkpoints
	if err := m.Delete(ctx, "a", false); err != nil {
		t.Fatal(err)
	}
	if !rt.snaps["one"] {
		t.Fatal("non-purge delete must keep snapshots")
	}
	if cps, _ := m.listCheckpoints("a"); len(cps) != 1 {
		t.Fatal("non-purge delete must keep checkpoints")
	}
	if err := m.Delete(ctx, "a", true); err != nil {
		t.Fatal(err)
	}
	if rt.snaps["one"] {
		t.Fatal("purge must delete snapshots")
	}
	if _, err := os.Stat(m.checkpointsDir("a")); err == nil {
		t.Fatal("purge must remove checkpoint archives")
	}
}

func (r *recRT) Capabilities() runtime.Capabilities {
	return runtime.Capabilities{HostVolumes: !r.noHostVolumes}
}
func (r *recRT) Purge(context.Context, string) error { return nil }

func TestRuntimesWithOwnDisksNeverTouchHostWorkspaceDirs(t *testing.T) {
	m, rt, ws, _ := setup(t, runtime.StateRunning)
	rt.noHostVolumes = true
	os.RemoveAll(ws) // there are no host directories for this runtime
	ctx := context.Background()

	cp, err := m.Checkpoint(ctx, "a", "vm-cp", "")
	if err != nil {
		t.Fatalf("checkpoint without host volumes: %v", err)
	}
	if cp.Bytes != 0 {
		t.Fatalf("no archives expected, got %d bytes", cp.Bytes)
	}
	if _, err := os.Stat(filepath.Join(m.checkpointDir("a", "vm-cp"), "workspace.tar.gz")); err == nil {
		t.Fatal("must not archive host directories that do not exist")
	}
	rt.calls = nil
	res, err := m.Rollback(ctx, "a", "vm-cp", true)
	if err != nil {
		t.Fatalf("rollback without host volumes: %v", err)
	}
	if got := strings.Join(rt.calls, ","); got != "stop,restore:vm-cp,start" {
		t.Fatalf("calls: %s", got)
	}
	if res.Agent.State != runtime.StateRunning {
		t.Fatalf("%+v", res.Agent)
	}
	if _, err := os.Stat(ws); err == nil {
		t.Fatal("rollback must not recreate host workspace directories")
	}
}

// By default a checkpoint must not become another plaintext copy of the
// browser's logged-in sessions.
func TestCheckpointDefaultLeavesLoginsOutOfTheArchive(t *testing.T) {
	m, _, ws, br := setup(t, runtime.StateStopped)
	put(t, filepath.Join(ws, "f"), "work")
	put(t, filepath.Join(br, "Default", "Preferences"), "prefs")
	put(t, filepath.Join(br, "Default", "Cookies"), "session-cookie")
	put(t, filepath.Join(br, "Default", "Login Data"), "saved-password")
	put(t, filepath.Join(br, "Default", "Network", "Cookies"), "net-cookie")
	put(t, filepath.Join(br, "Default", "Local Storage", "leveldb", "000003.log"), "token")
	cp, err := m.Checkpoint(context.Background(), "a", "c1", "")
	if err != nil {
		t.Fatal(err)
	}
	if cp.Browser != BrowserNoLogins {
		t.Fatalf("browser mode %q", cp.Browser)
	}
	// wreck the live profile, then roll back: preferences return, logins do not
	put(t, filepath.Join(br, "Default", "Preferences"), "changed")
	if _, err := m.Rollback(context.Background(), "a", "c1", true); err != nil {
		t.Fatal(err)
	}
	if got := get(t, filepath.Join(br, "Default", "Preferences")); got != "prefs" {
		t.Fatalf("preferences not restored: %q", got)
	}
	for _, f := range []string{"Cookies", "Login Data", "Network/Cookies", "Local Storage/leveldb/000003.log"} {
		if got := get(t, filepath.Join(br, "Default", filepath.FromSlash(f))); got != "<missing>" {
			t.Fatalf("%s leaked into the checkpoint archive: %q", f, got)
		}
	}
}

func TestCheckpointBrowserFullKeepsEverything(t *testing.T) {
	m, _, _, br := setup(t, runtime.StateStopped)
	m.SetCheckpointBrowser(BrowserFull)
	put(t, filepath.Join(br, "Default", "Cookies"), "session-cookie")
	if _, err := m.Checkpoint(context.Background(), "a", "c1", ""); err != nil {
		t.Fatal(err)
	}
	put(t, filepath.Join(br, "Default", "Cookies"), "other")
	if _, err := m.Rollback(context.Background(), "a", "c1", true); err != nil {
		t.Fatal(err)
	}
	if got := get(t, filepath.Join(br, "Default", "Cookies")); got != "session-cookie" {
		t.Fatalf("full mode must restore cookies, got %q", got)
	}
}

func TestCheckpointBrowserNoneArchivesNothingAndRollbackKeepsLiveProfile(t *testing.T) {
	m, _, ws, br := setup(t, runtime.StateStopped)
	m.SetCheckpointBrowser(BrowserNone)
	put(t, filepath.Join(ws, "f"), "v1")
	put(t, filepath.Join(br, "Default", "Preferences"), "live")
	cp, err := m.Checkpoint(context.Background(), "a", "c1", "")
	if err != nil {
		t.Fatal(err)
	}
	if cp.Browser != BrowserNone {
		t.Fatalf("mode %q", cp.Browser)
	}
	if _, err := os.Stat(filepath.Join(m.checkpointDir("a", "c1"), "browser.tar.gz")); err == nil {
		t.Fatal("browser archive must not exist in none mode")
	}
	put(t, filepath.Join(ws, "f"), "v2")
	put(t, filepath.Join(br, "Default", "Preferences"), "newer-live")
	if _, err := m.Rollback(context.Background(), "a", "c1", true); err != nil {
		t.Fatal(err)
	}
	if got := get(t, filepath.Join(ws, "f")); got != "v1" {
		t.Fatalf("workspace not restored: %q", got)
	}
	if got := get(t, filepath.Join(br, "Default", "Preferences")); got != "newer-live" {
		t.Fatalf("the live browser profile must be left alone, got %q", got)
	}
}

// A checkpoint made before the setting existed has no mode and holds the full profile.
func TestOldCheckpointWithoutModeStillRestoresFullProfile(t *testing.T) {
	m, _, _, br := setup(t, runtime.StateStopped)
	m.SetCheckpointBrowser(BrowserFull)
	put(t, filepath.Join(br, "Default", "Cookies"), "old")
	if _, err := m.Checkpoint(context.Background(), "a", "c1", ""); err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(m.checkpointDir("a", "c1"), "meta.json")
	b, _ := os.ReadFile(meta)
	b = []byte(strings.Replace(string(b), `"browser": "full",`, "", 1))
	b = []byte(strings.Replace(string(b), `,
  "browser": "full"`, "", 1))
	os.WriteFile(meta, b, 0o600)
	put(t, filepath.Join(br, "Default", "Cookies"), "changed")
	m.SetCheckpointBrowser(BrowserNoLogins) // new default must not affect how an old one restores
	if _, err := m.Rollback(context.Background(), "a", "c1", true); err != nil {
		t.Fatal(err)
	}
	if got := get(t, filepath.Join(br, "Default", "Cookies")); got != "old" {
		t.Fatalf("old checkpoint must restore the full profile, got %q", got)
	}
}
