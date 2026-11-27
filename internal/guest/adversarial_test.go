package guest

import (
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Generates thousands of hostile-looking paths from a vocabulary of dot
// segments, symlinks (to outside, to inside, loops, dangling), separators and
// odd bytes, and checks the single property that matters: whenever resolve()
// agrees to a path, the real location is inside the workspace.
func TestResolveNeverEscapesTheWorkspace(t *testing.T) {
	s := newTestServer(t)
	outside := t.TempDir()
	os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o600)
	os.MkdirAll(filepath.Join(s.Workdir, "dir/sub"), 0o700)
	for name, target := range map[string]string{
		"out":      outside,
		"outfile":  filepath.Join(outside, "secret"),
		"in":       "dir",
		"loop":     "loop",
		"dangling": filepath.Join(outside, "does-not-exist"),
		"up":       "..",
		"upup":     "../..",
		"root":     "/",
		"proc":     "/proc/self/root",
	} {
		os.Symlink(target, filepath.Join(s.Workdir, name))
	}
	os.Symlink("../../", filepath.Join(s.Workdir, "dir/sub/escape"))

	vocab := []string{"..", ".", "dir", "sub", "out", "outfile", "in", "loop", "dangling", "up", "upup", "root", "proc",
		"escape", "new", "a b", "secret", "etc", "passwd", "", "~", "$HOME", "..\\x", "\t", ".hidden"}
	rootReal, _ := filepath.EvalSymlinks(s.Workdir)
	rng := rand.New(rand.NewSource(1))
	accepted := 0
	for i := 0; i < 20000; i++ {
		n := 1 + rng.Intn(6)
		parts := make([]string, n)
		for j := range parts {
			parts[j] = vocab[rng.Intn(len(vocab))]
		}
		p := strings.Join(parts, []string{"/", "//", "/./"}[rng.Intn(3)])
		if rng.Intn(4) == 0 {
			p = "/" + p
		}
		if rng.Intn(6) == 0 {
			p = s.Workdir + "/" + p
		}
		full, err := s.resolve(p)
		if err != nil {
			continue
		}
		accepted++
		// where would the OS really put it? resolve the deepest existing ancestor
		real := full
		for {
			if r, err := filepath.EvalSymlinks(real); err == nil {
				real = r
				break
			}
			up := filepath.Dir(real)
			if up == real {
				break
			}
			real = up
		}
		if !within(rootReal, real) {
			t.Fatalf("resolve accepted %q -> %q, which really lives at %q (outside %q)", p, full, real, rootReal)
		}
	}
	if accepted < 100 {
		t.Fatalf("test is not exercising anything: only %d accepted paths", accepted)
	}
}
