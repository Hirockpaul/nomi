package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func keys(t *testing.T) (*ecdh.PublicKey, *ecdh.PrivateKey, string) {
	t.Helper()
	pub, priv, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	p, err := ParsePrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	pk, _ := ecdh.X25519().NewPublicKey(pub)
	return pk, p, priv
}

func tree(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	w := func(rel string, data []byte, mode os.FileMode) {
		p := filepath.Join(d, rel)
		os.MkdirAll(filepath.Dir(p), 0o700)
		if err := os.WriteFile(p, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	big := make([]byte, 300_000) // several encryption chunks, compressible and not
	rand.Read(big[:150_000])
	w("config.yaml", []byte("egress: true\n"), 0o600)
	w("secrets/keys.json", []byte(`{"sealed":"yes"}`), 0o600)
	w("agents/a/workspace/big.bin", big, 0o644)
	w("agents/a/workspace/run.sh", []byte("#!/bin/sh\n"), 0o755)
	w("nomid.sock", []byte("not a real socket, but excluded by name"), 0o600)
	w("session", []byte("admin session token"), 0o600)
	w("firecracker/bin/firecracker", []byte("binary"), 0o755)
	w("egress/logs/events.jsonl", []byte("noise"), 0o600)
	os.MkdirAll(filepath.Join(d, "empty-dir"), 0o700)
	os.Symlink("workspace/run.sh", filepath.Join(d, "agents/a/link"))
	os.Symlink("/etc/passwd", filepath.Join(d, "agents/a/abs-link"))
	return d
}

func create(t *testing.T, src string, pub *ecdh.PublicKey, extra map[string][]byte) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "b.nbk")
	if _, err := Create(dst, pub, Options{DataDir: src, Extra: extra, NomiVersion: "test", AuditHead: "abc"}); err != nil {
		t.Fatal(err)
	}
	return dst
}

func same(t *testing.T, a, b string, rel string) {
	t.Helper()
	x, e1 := os.ReadFile(filepath.Join(a, rel))
	y, e2 := os.ReadFile(filepath.Join(b, rel))
	if e1 != nil || e2 != nil || !bytes.Equal(x, y) {
		t.Fatalf("%s differs after restore (%v %v)", rel, e1, e2)
	}
}

func TestRoundTripRestoresEverythingAndNothingExcluded(t *testing.T) {
	pub, priv, _ := keys(t)
	src := tree(t)
	file := create(t, src, pub, map[string][]byte{"agents.json": []byte(`[{"name":"a"}]`)})

	if err := CheckFile(file); err != nil {
		t.Fatal(err)
	}
	m, err := Verify(file, priv)
	if err != nil || m.AuditHead != "abc" || m.NomiVer != "test" {
		t.Fatalf("verify: %v %+v", err, m)
	}

	dest := filepath.Join(t.TempDir(), "restored")
	_, extras, err := Restore(file, priv, dest, RestoreOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if string(extras["agents.json"]) != `[{"name":"a"}]` {
		t.Fatalf("extras: %v", extras)
	}
	for _, rel := range []string{"config.yaml", "secrets/keys.json", "agents/a/workspace/big.bin", "agents/a/workspace/run.sh"} {
		same(t, src, dest, rel)
	}
	if fi, _ := os.Stat(filepath.Join(dest, "agents/a/workspace/run.sh")); fi.Mode().Perm() != 0o755 {
		t.Errorf("mode lost: %v", fi.Mode())
	}
	if _, err := os.Stat(filepath.Join(dest, "empty-dir")); err != nil {
		t.Errorf("empty directory lost: %v", err)
	}
	if l, _ := os.Readlink(filepath.Join(dest, "agents/a/link")); l != "workspace/run.sh" {
		t.Errorf("symlink: %q", l)
	}
	for _, gone := range []string{"nomid.sock", "session", "firecracker/bin/firecracker", "egress/logs/events.jsonl"} {
		if _, err := os.Stat(filepath.Join(dest, gone)); err == nil {
			t.Errorf("%s must not be in a backup", gone)
		}
	}
}

func TestBackupFileRevealsNothingWithoutTheKey(t *testing.T) {
	pub, _, _ := keys(t)
	src := tree(t)
	file := create(t, src, pub, nil)
	b, _ := os.ReadFile(file)
	for _, leak := range []string{"egress: true", "sealed", "run.sh", "config.yaml", "workspace", "#!/bin/sh"} {
		if bytes.Contains(b, []byte(leak)) {
			t.Fatalf("plaintext %q visible in the backup file", leak)
		}
	}
	// a different key cannot open it
	_, other, _ := keys(t)
	if _, err := Verify(file, other); !errors.Is(err, ErrBadKey) {
		t.Fatalf("wrong key: %v", err)
	}
	if fi, _ := os.Stat(file); fi.Mode().Perm() != 0o600 {
		t.Errorf("backup mode %v", fi.Mode())
	}
}

func TestEveryKindOfDamageIsDetected(t *testing.T) {
	pub, priv, _ := keys(t)
	file := create(t, tree(t), pub, nil)
	orig, _ := os.ReadFile(file)
	bad := func(name string, mut func([]byte) []byte) {
		t.Helper()
		p := filepath.Join(t.TempDir(), "x.nbk")
		os.WriteFile(p, mut(append([]byte(nil), orig...)), 0o600)
		if _, err := Verify(p, priv); err == nil {
			t.Errorf("%s: damage not detected", name)
		}
		dest := filepath.Join(t.TempDir(), "r")
		if _, _, err := Restore(p, priv, dest, RestoreOptions{}); err == nil {
			t.Errorf("%s: restore succeeded", name)
		}
		if _, err := os.Stat(dest); err == nil {
			t.Errorf("%s: partial restore left behind", name)
		}
	}
	for _, off := range []int{len(orig) / 2, len(orig) - 1, len(orig) - 30, 400} {
		off := off
		bad("bit flip", func(b []byte) []byte { b[off] ^= 0x40; return b })
	}
	bad("truncated", func(b []byte) []byte { return b[:len(b)/2] })
	bad("truncated at a chunk boundary", func(b []byte) []byte { return b[:len(b)-20] })
	bad("appended data", func(b []byte) []byte { return append(b, 'x') })
	bad("empty", func(b []byte) []byte { return nil })
	bad("swapped chunks", func(b []byte) []byte {
		// find two chunk records after the header and swap their bodies
		i := bytes.IndexByte(b, '\n') + 1
		i += bytes.IndexByte(b[i:], '\n') + 1
		n := int(b[i])<<24 | int(b[i+1])<<16 | int(b[i+2])<<8 | int(b[i+3])
		j := i + 4 + n
		m := int(b[j])<<24 | int(b[j+1])<<16 | int(b[j+2])<<8 | int(b[j+3])
		if n != m {
			t.Skip("chunks differ in size")
		}
		c1 := append([]byte(nil), b[i+4:i+4+n]...)
		copy(b[i+4:], b[j+4:j+4+m])
		copy(b[j+4:], c1)
		return b
	})
	// the sidecar catches transit damage without any key
	p := filepath.Join(t.TempDir(), "y.nbk")
	os.WriteFile(p, orig, 0o600)
	os.WriteFile(p+".sha256", []byte("0000  y.nbk\n"), 0o600)
	if CheckFile(p) == nil {
		t.Error("checksum mismatch not detected")
	}
}

// craft builds a correctly encrypted, correctly hashed archive with hostile
// entries, to prove the restore side defends itself (a backup may come from
// anywhere).
func craft(t *testing.T, pub *ecdh.PublicKey, entries []tar.Header, bodies map[string]string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "evil.nbk")
	f, _ := os.Create(p)
	ew, _ := newEncWriter(f, pub, "now")
	gz := gzip.NewWriter(ew)
	tw := tar.NewWriter(gz)
	man := Manifest{Version: 1, Files: map[string]string{}}
	for _, h := range entries {
		h := h
		body := bodies[h.Name]
		h.Size = int64(len(body))
		tw.WriteHeader(&h)
		tw.Write([]byte(body))
		if h.Typeflag == tar.TypeReg {
			man.Files[h.Name] = sha(body)
			if strings.HasPrefix(body, "LIE:") {
				man.Files[h.Name] = sha("something else")
			}
		}
	}
	mb, _ := json.Marshal(man)
	tw.WriteHeader(&tar.Header{Name: ManifestName, Size: int64(len(mb)), Typeflag: tar.TypeReg, Mode: 0o600})
	tw.Write(mb)
	tw.Close()
	gz.Close()
	ew.Close()
	f.Close()
	return p
}

func sha(s string) string {
	h := sha256Sum([]byte(s))
	return h
}

func TestRestoreRefusesHostileArchives(t *testing.T) {
	pub, priv, _ := keys(t)
	outside := t.TempDir()
	cases := map[string][]tar.Header{
		"dotdot":     {{Name: "data/../../evil", Typeflag: tar.TypeReg, Mode: 0o600}},
		"absolute":   {{Name: "/etc/evil", Typeflag: tar.TypeReg, Mode: 0o600}},
		"unprefixed": {{Name: "evil", Typeflag: tar.TypeReg, Mode: 0o600}},
		"symlink parent": {
			{Name: "data/x", Typeflag: tar.TypeSymlink, Linkname: outside},
			{Name: "data/x/pwned", Typeflag: tar.TypeReg, Mode: 0o600},
		},
		"hardlink": {{Name: "data/h", Typeflag: tar.TypeLink, Linkname: "/etc/passwd"}},
		"device":   {{Name: "data/dev", Typeflag: tar.TypeChar}},
	}
	for name, es := range cases {
		file := craft(t, pub, es, map[string]string{"data/../../evil": "x", "/etc/evil": "x", "evil": "x", "data/x/pwned": "x"})
		dest := filepath.Join(t.TempDir(), "r")
		if _, _, err := Restore(file, priv, dest, RestoreOptions{}); err == nil {
			t.Errorf("%s: hostile archive was restored", name)
		}
	}
	if des, _ := os.ReadDir(outside); len(des) != 0 {
		t.Fatalf("a symlink was followed: %v", des)
	}
}

func TestRestoreNeverOverwritesAndDryRunWritesNothing(t *testing.T) {
	pub, priv, _ := keys(t)
	file := create(t, tree(t), pub, nil)
	busy := t.TempDir()
	os.WriteFile(filepath.Join(busy, "precious"), []byte("keep"), 0o600)
	if _, _, err := Restore(file, priv, busy, RestoreOptions{}); err == nil {
		t.Fatal("restore into a non-empty directory must be refused")
	}
	if b, _ := os.ReadFile(filepath.Join(busy, "precious")); string(b) != "keep" {
		t.Fatal("existing data was damaged")
	}
	dest := filepath.Join(t.TempDir(), "nope")
	if _, _, err := Restore(file, priv, dest, RestoreOptions{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("dry run created files")
	}
}

func TestKeyFormatAndParsing(t *testing.T) {
	_, _, s := keys(t)
	if !strings.HasPrefix(s, "NBK-") {
		t.Fatal(s)
	}
	for _, v := range []string{strings.ToLower(s), strings.ReplaceAll(s, "-", " "), "  " + s + "\n", strings.TrimPrefix(s, "NBK-")} {
		if _, err := ParsePrivateKey(v); err != nil {
			t.Errorf("%q: %v", v, err)
		}
	}
	for _, v := range []string{"", "NBK-AAAA", "hello"} {
		if _, err := ParsePrivateKey(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
	pubB, _, _ := GenerateKey()
	p := filepath.Join(t.TempDir(), "r.pub")
	SaveRecipient(p, pubB)
	if _, err := LoadRecipient(p); err != nil {
		t.Fatal(err)
	}
}

func TestPruneKeepsNewestAndAppliesRetention(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	mk := func(name string, age time.Duration) {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("x"), 0o600)
		os.WriteFile(p+".sha256", []byte("x"), 0o600)
		os.Chtimes(p, now.Add(-age), now.Add(-age))
	}
	mk("a.nbk", 1*time.Hour)
	mk("b.nbk", 30*time.Hour)
	mk("c.nbk", 50*time.Hour)
	mk("d.nbk", 400*time.Hour)
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("not a backup"), 0o600)

	removed, err := Prune(dir, 2, 100*time.Hour, now)
	if err != nil || len(removed) != 1 || !strings.HasSuffix(removed[0], "d.nbk") {
		t.Fatalf("keep last 2 + 100h: removed %v %v", removed, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "d.nbk.sha256")); err == nil {
		t.Fatal("sidecar left behind")
	}
	removed, _ = Prune(dir, 1, 0, now)
	left, _ := List(dir)
	if len(left) != 1 || !strings.HasSuffix(left[0].Path, "a.nbk") {
		t.Fatalf("must keep exactly the newest: %v (removed %v)", left, removed)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes.txt")); err != nil {
		t.Fatal("pruning touched a non-backup file")
	}
	// never zero
	Prune(dir, 0, 0, now)
	if left, _ := List(dir); len(left) != 1 {
		t.Fatal("prune deleted the last backup")
	}
}

var _ = io.EOF

func TestManifestMustMatchWhatIsInTheArchive(t *testing.T) {
	pub, priv, _ := keys(t)
	file := craft(t, pub, []tar.Header{{Name: "data/f", Typeflag: tar.TypeReg, Mode: 0o600}}, map[string]string{"data/f": "LIE: content"})
	if _, err := Verify(file, priv); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("manifest hash mismatch must be reported as corruption: %v", err)
	}
	ok := craft(t, pub, []tar.Header{{Name: "data/f", Typeflag: tar.TypeReg, Mode: 0o600}}, map[string]string{"data/f": "honest"})
	if _, err := Verify(ok, priv); err != nil {
		t.Fatalf("control: %v", err)
	}
}
