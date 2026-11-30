//go:build linux

package guest

import (
	"os"
	"path/filepath"
	"testing"
)

func TestChownTreeMigratesOnceAndKeepsTheDirPrivate(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "Default"), 0o755)
	os.WriteFile(filepath.Join(dir, "Default", "Cookies"), []byte("c"), 0o644)
	var chowned []string
	chown := func(p string, uid, gid int) error {
		if uid != BrowserUID || gid != BrowserGID {
			t.Errorf("chown %s to %d:%d", p, uid, gid)
		}
		chowned = append(chowned, p)
		return nil
	}
	if err := chownTree(dir, BrowserUID, BrowserGID, chown); err != nil {
		t.Fatal(err)
	}
	if len(chowned) < 4 { // dir, Default, Cookies, marker
		t.Fatalf("expected the whole tree and the marker: %v", chowned)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("browser dir mode %v, want 0700", fi.Mode().Perm())
	}
	chowned = nil
	if err := chownTree(dir, BrowserUID, BrowserGID, chown); err != nil || len(chowned) != 0 {
		t.Fatalf("second boot must not walk the tree again: %v %v", err, chowned)
	}
}
