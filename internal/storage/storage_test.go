package storage

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, p, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(s), 0o640); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestArchiveRestoreRoundTrip(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "ws")
	write(t, filepath.Join(dir, "a.txt"), "one")
	write(t, filepath.Join(dir, "sub/deep/b.txt"), "two")
	os.Symlink("a.txt", filepath.Join(dir, "ln"))
	os.MkdirAll(filepath.Join(dir, "empty"), 0o755)
	arc := filepath.Join(base, "ws.tar.gz")
	if n, err := Archive(dir, arc); err != nil || n == 0 {
		t.Fatalf("archive: %d %v", n, err)
	}

	// mutate: change, delete, add
	write(t, filepath.Join(dir, "a.txt"), "CHANGED")
	os.RemoveAll(filepath.Join(dir, "sub"))
	write(t, filepath.Join(dir, "new.txt"), "new")

	st, err := Stage(arc, dir)
	if err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dir, "a.txt")) != "CHANGED" {
		t.Fatal("Stage must not touch the target before Commit")
	}
	if err := st.Commit(); err != nil {
		t.Fatal(err)
	}
	if read(t, filepath.Join(dir, "a.txt")) != "one" || read(t, filepath.Join(dir, "sub/deep/b.txt")) != "two" {
		t.Fatal("content not restored")
	}
	if _, err := os.Stat(filepath.Join(dir, "new.txt")); err == nil {
		t.Fatal("file created after the checkpoint must be gone")
	}
	if l, _ := os.Readlink(filepath.Join(dir, "ln")); l != "a.txt" {
		t.Fatalf("symlink: %q", l)
	}
	if fi, err := os.Stat(filepath.Join(dir, "empty")); err != nil || !fi.IsDir() {
		t.Fatal("empty dir lost")
	}
	if fi, _ := os.Stat(filepath.Join(dir, "a.txt")); fi.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
	for _, leftover := range []string{dir + ".old", dir + ".restore"} {
		if _, err := os.Stat(leftover); err == nil {
			t.Fatalf("leftover %s", leftover)
		}
	}
}

func TestAbortLeavesTargetUntouched(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "ws")
	write(t, filepath.Join(dir, "a"), "x")
	arc := filepath.Join(base, "a.tgz")
	Archive(dir, arc)
	st, _ := Stage(arc, dir)
	st.Abort()
	if read(t, filepath.Join(dir, "a")) != "x" {
		t.Fatal("target changed")
	}
	if _, err := os.Stat(dir + ".restore"); err == nil {
		t.Fatal("staging dir not removed")
	}
}

func malicious(t *testing.T, entries []tar.Header, bodies map[string]string) string {
	arc := filepath.Join(t.TempDir(), "evil.tgz")
	f, _ := os.Create(arc)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, h := range entries {
		h := h
		h.Size = int64(len(bodies[h.Name]))
		tw.WriteHeader(&h)
		tw.Write([]byte(bodies[h.Name]))
	}
	tw.Close()
	gz.Close()
	f.Close()
	return arc
}

func TestRestoreRejectsMaliciousArchives(t *testing.T) {
	outside := t.TempDir()
	cases := map[string][]tar.Header{
		"dotdot":   {{Name: "../escape", Typeflag: tar.TypeReg, Mode: 0o644}},
		"deep":     {{Name: "a/../../escape", Typeflag: tar.TypeReg, Mode: 0o644}},
		"absolute": {{Name: outside + "/abs", Typeflag: tar.TypeReg, Mode: 0o644}},
		"through symlink": {
			{Name: "ln", Typeflag: tar.TypeSymlink, Linkname: outside},
			{Name: "ln/pwned", Typeflag: tar.TypeReg, Mode: 0o644},
		},
		"device":   {{Name: "dev", Typeflag: tar.TypeChar, Mode: 0o644}},
		"hardlink": {{Name: "hl", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"}},
	}
	for name, hs := range cases {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "ws")
			write(t, filepath.Join(dir, "keep"), "keep")
			if _, err := Stage(malicious(t, hs, map[string]string{"ln/pwned": "x"}), dir); err == nil {
				t.Fatal("expected error")
			}
			if read(t, filepath.Join(dir, "keep")) != "keep" {
				t.Fatal("target modified by failed restore")
			}
		})
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Fatalf("files escaped to %s: %v", outside, entries)
	}
}

func TestCorruptArchiveFailsSafely(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "ws")
	write(t, filepath.Join(dir, "keep"), "keep")
	arc := filepath.Join(base, "bad.tgz")
	os.WriteFile(arc, []byte("not a gzip"), 0o600)
	if _, err := Stage(arc, dir); err == nil {
		t.Fatal("expected error")
	}
	if read(t, filepath.Join(dir, "keep")) != "keep" {
		t.Fatal("target modified")
	}
}

func TestDirSize(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a"), "12345")
	write(t, filepath.Join(dir, "d/b"), "123")
	if n, err := DirSize(dir); err != nil || n != 8 {
		t.Fatalf("%d %v", n, err)
	}
	if n, err := DirSize(filepath.Join(dir, "missing")); err != nil || n != 0 {
		t.Fatalf("missing dir: %d %v", n, err)
	}
}
