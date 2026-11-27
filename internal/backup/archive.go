package backup

import (
	"archive/tar"
	"compress/gzip"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ManifestName is the last entry of every archive.
const ManifestName = "MANIFEST.json"

// Manifest lists everything in a backup with its hash, so a restore can prove
// it got back exactly what was saved.
type Manifest struct {
	Version   int               `json:"version"`
	Created   time.Time         `json:"created"`
	NomiVer   string            `json:"nomi_version"`
	Files     map[string]string `json:"files"` // path -> sha256 (regular files)
	Links     map[string]string `json:"links"` // path -> target
	Dirs      []string          `json:"dirs"`
	AuditHead string            `json:"audit_head,omitempty"`
	Notes     []string          `json:"notes,omitempty"`
}

// Options control Create.
type Options struct {
	// DataDir is the directory to save.
	DataDir string
	// Exclude reports paths (relative, slash-separated) to leave out.
	Exclude func(rel string, isDir bool) bool
	// Extra are additional files written into the archive (relative path ->
	// content), e.g. a snapshot of the agent list.
	Extra map[string][]byte
	// NomiVersion and AuditHead are recorded in the manifest.
	NomiVersion string
	AuditHead   string
	Notes       []string
	Now         func() time.Time
}

// DefaultExclude leaves out what is runtime-only or can be reinstalled, never
// anything that holds state.
func DefaultExclude(rel string, isDir bool) bool {
	switch rel {
	case "nomid.sock", "session", "dashboard-token", "nomid.log", "backups":
		return true
	case "firecracker/bin", "firecracker/kernel", "firecracker/base", "egress/logs":
		return true
	}
	return strings.HasSuffix(rel, ".sock") || strings.HasSuffix(rel, ".partial") || strings.HasSuffix(rel, ".tmp")
}

// Result describes a finished backup.
type Result struct {
	Path   string `json:"path"`
	Bytes  int64  `json:"bytes"`
	Files  int    `json:"files"`
	SHA256 string `json:"sha256"`
}

type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// Create writes an encrypted backup of opt.DataDir to dst (a file path). The
// file is written under a temporary name and renamed only when complete.
func Create(dst string, pub *ecdh.PublicKey, opt Options) (Result, error) {
	if opt.Now == nil {
		opt.Now = time.Now
	}
	if opt.Exclude == nil {
		opt.Exclude = DefaultExclude
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return Result{}, err
	}
	tmp := dst + ".partial"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Result{}, err
	}
	ok := false
	defer func() {
		f.Close()
		if !ok {
			os.Remove(tmp)
		}
	}()
	h := sha256.New()
	cw := &countWriter{w: io.MultiWriter(f, h)}
	created := opt.Now().UTC()
	ew, err := newEncWriter(cw, pub, created.Format(time.RFC3339))
	if err != nil {
		return Result{}, err
	}
	gz := gzip.NewWriter(ew)
	tw := tar.NewWriter(gz)
	man := Manifest{Version: 1, Created: created, NomiVer: opt.NomiVersion, AuditHead: opt.AuditHead, Notes: opt.Notes,
		Files: map[string]string{}, Links: map[string]string{}}

	put := func(name string, data []byte, mode int64) error {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: int64(len(data)), ModTime: created, Typeflag: tar.TypeReg}); err != nil {
			return err
		}
		_, err := tw.Write(data)
		sum := sha256.Sum256(data)
		man.Files[name] = hex.EncodeToString(sum[:])
		return err
	}
	extraNames := make([]string, 0, len(opt.Extra))
	for n := range opt.Extra {
		extraNames = append(extraNames, n)
	}
	sort.Strings(extraNames)
	for _, n := range extraNames {
		if err := put("_nomi/"+n, opt.Extra[n], 0o600); err != nil {
			return Result{}, err
		}
	}

	root := filepath.Clean(opt.DataDir)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, _ := filepath.Rel(root, p)
		if rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if opt.Exclude(rel, d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			man.Dirs = append(man.Dirs, rel)
			return tw.WriteHeader(&tar.Header{Name: "data/" + rel + "/", Mode: int64(info.Mode().Perm()), ModTime: info.ModTime(), Typeflag: tar.TypeDir})
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			man.Links[rel] = target
			return tw.WriteHeader(&tar.Header{Name: "data/" + rel, Linkname: target, ModTime: info.ModTime(), Typeflag: tar.TypeSymlink, Mode: 0o777})
		case info.Mode().IsRegular():
			src, err := os.Open(p)
			if err != nil {
				return err
			}
			defer src.Close()
			// The size may change while we read (a running computer); copy exactly
			// what the header says so the tar stays valid.
			hdr := &tar.Header{Name: "data/" + rel, Mode: int64(info.Mode().Perm()), Size: info.Size(), ModTime: info.ModTime(), Typeflag: tar.TypeReg}
			if err := tw.WriteHeader(hdr); err != nil {
				return err
			}
			fh := sha256.New()
			n, err := io.Copy(io.MultiWriter(tw, fh), io.LimitReader(src, info.Size()))
			if err != nil {
				return err
			}
			if n < info.Size() { // file shrank: pad so the entry is complete and flag it
				pad := make([]byte, info.Size()-n)
				tw.Write(pad)
				fh.Write(pad)
				man.Notes = append(man.Notes, "file shrank during backup: "+rel)
			}
			man.Files["data/"+rel] = hex.EncodeToString(fh.Sum(nil))
			return nil
		default:
			return nil // sockets, FIFOs, devices are runtime-only
		}
	})
	if err != nil {
		return Result{}, err
	}
	sort.Strings(man.Dirs)
	mb, _ := json.MarshalIndent(man, "", "  ")
	if err := tw.WriteHeader(&tar.Header{Name: ManifestName, Mode: 0o600, Size: int64(len(mb)), ModTime: created, Typeflag: tar.TypeReg}); err != nil {
		return Result{}, err
	}
	if _, err := tw.Write(mb); err != nil {
		return Result{}, err
	}
	if err := tw.Close(); err != nil {
		return Result{}, err
	}
	if err := gz.Close(); err != nil {
		return Result{}, err
	}
	if err := ew.Close(); err != nil {
		return Result{}, err
	}
	if err := f.Sync(); err != nil {
		return Result{}, err
	}
	if err := f.Close(); err != nil {
		return Result{}, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return Result{}, err
	}
	ok = true
	sum := hex.EncodeToString(h.Sum(nil))
	_ = os.WriteFile(dst+".sha256", []byte(sum+"  "+filepath.Base(dst)+"\n"), 0o600)
	return Result{Path: dst, Bytes: cw.n, Files: len(man.Files), SHA256: sum}, nil
}

// CheckFile verifies the sidecar checksum without any key: it detects
// corruption in storage or transit, not malicious change (the key-based
// Verify covers that).
func CheckFile(path string) error {
	want, err := os.ReadFile(path + ".sha256")
	if err != nil {
		return fmt.Errorf("no checksum file next to the backup: %w", err)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.HasPrefix(string(want), got) {
		return errors.New("checksum mismatch: the backup file changed or was damaged after it was written")
	}
	return nil
}

// entryFn receives each tar entry while reading a backup.
type entryFn func(h *tar.Header, r io.Reader) error

// walk decrypts the file and calls fn for every entry, then checks the
// manifest against what was read. It returns the manifest.
func walk(src io.Reader, priv *ecdh.PrivateKey, fn entryFn) (Manifest, error) {
	var man Manifest
	dr, _, err := newDecReader(src, priv)
	if err != nil {
		return man, err
	}
	gz, err := gzip.NewReader(dr)
	if err != nil {
		return man, wrapCorrupt(err)
	}
	tr := tar.NewReader(gz)
	seen := map[string]string{}
	haveMan := false
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return man, wrapCorrupt(err)
		}
		if haveMan {
			return man, ErrCorrupt // nothing may follow the manifest
		}
		if h.Name == ManifestName {
			b, err := io.ReadAll(io.LimitReader(tr, 256<<20))
			if err != nil {
				return man, wrapCorrupt(err)
			}
			if err := json.Unmarshal(b, &man); err != nil {
				return man, ErrCorrupt
			}
			haveMan = true
			continue
		}
		var body io.Reader = tr
		var sum = sha256.New()
		if h.Typeflag == tar.TypeReg {
			body = io.TeeReader(tr, sum)
		}
		if fn != nil {
			if err := fn(h, body); err != nil {
				return man, err
			}
		}
		if _, err := io.Copy(io.Discard, body); err != nil { // finish + hash
			return man, wrapCorrupt(err)
		}
		if h.Typeflag == tar.TypeReg {
			seen[h.Name] = hex.EncodeToString(sum.Sum(nil))
		}
	}
	// Drain so the final-chunk and trailing-data checks run.
	if _, err := io.Copy(io.Discard, gz); err != nil {
		return man, wrapCorrupt(err)
	}
	if !haveMan {
		return man, fmt.Errorf("%w: no manifest", ErrCorrupt)
	}
	if len(seen) != len(man.Files) {
		return man, fmt.Errorf("%w: manifest lists %d files, archive has %d", ErrCorrupt, len(man.Files), len(seen))
	}
	for name, want := range man.Files {
		if seen[name] != want {
			return man, fmt.Errorf("%w: %s does not match its recorded hash", ErrCorrupt, name)
		}
	}
	return man, nil
}

func wrapCorrupt(err error) error {
	if errors.Is(err, ErrCorrupt) || errors.Is(err, ErrBadKey) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrCorrupt, err)
}

// Verify decrypts the whole backup and checks every file against the manifest.
func Verify(file string, priv *ecdh.PrivateKey) (Manifest, error) {
	f, err := os.Open(file)
	if err != nil {
		return Manifest{}, err
	}
	defer f.Close()
	return walk(f, priv, nil)
}

// RestoreOptions control Restore.
type RestoreOptions struct {
	// DryRun reads and verifies everything but writes nothing.
	DryRun bool
}

// Restore extracts the backup into dest, which must not exist or be empty. It
// never follows symbolic links, never writes outside dest, and only creates
// regular files, directories and symlinks. Everything is verified against the
// manifest; on any error the partial output is removed.
func Restore(file string, priv *ecdh.PrivateKey, dest string, opt RestoreOptions) (Manifest, map[string][]byte, error) {
	extras := map[string][]byte{}
	if !opt.DryRun {
		if err := checkEmptyDest(dest); err != nil {
			return Manifest{}, nil, err
		}
		if err := os.MkdirAll(dest, 0o700); err != nil {
			return Manifest{}, nil, err
		}
	}
	f, err := os.Open(file)
	if err != nil {
		return Manifest{}, nil, err
	}
	defer f.Close()
	created := dest
	man, err := walk(f, priv, func(h *tar.Header, r io.Reader) error {
		name := path.Clean(h.Name)
		if strings.HasPrefix(name, "_nomi/") {
			b, err := io.ReadAll(io.LimitReader(r, 64<<20))
			extras[strings.TrimPrefix(name, "_nomi/")] = b
			return err
		}
		rel, ok := strings.CutPrefix(name, "data/")
		if !ok || rel == "" || !fs.ValidPath(rel) {
			return fmt.Errorf("%w: unsafe path %q", ErrCorrupt, h.Name)
		}
		if opt.DryRun {
			return nil
		}
		return extract(created, rel, h, r)
	})
	if err != nil {
		if !opt.DryRun {
			os.RemoveAll(dest)
		}
		return man, nil, err
	}
	return man, extras, nil
}

func checkEmptyDest(dest string) error {
	des, err := os.ReadDir(dest)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(des) > 0 {
		return fmt.Errorf("%s is not empty: restore only into a new or empty directory (it never overwrites existing state)", dest)
	}
	return nil
}

// extract writes one entry under root without ever traversing a symlink.
func extract(root, rel string, h *tar.Header, r io.Reader) error {
	full := filepath.Join(root, filepath.FromSlash(rel))
	// every existing parent must be a real directory, not a link
	parent := root
	for _, part := range strings.Split(path.Dir(rel), "/") {
		if part == "." {
			continue
		}
		parent = filepath.Join(parent, part)
		fi, err := os.Lstat(parent)
		if errors.Is(err, os.ErrNotExist) {
			if err := os.Mkdir(parent, 0o700); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		if !fi.IsDir() {
			return fmt.Errorf("%w: %q has a non-directory parent", ErrCorrupt, rel)
		}
	}
	mode := fs.FileMode(h.Mode).Perm()
	switch h.Typeflag {
	case tar.TypeDir:
		if err := os.Mkdir(full, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		return os.Chmod(full, mode|0o700)
	case tar.TypeReg:
		out, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, r); err != nil {
			out.Close()
			return wrapCorrupt(err)
		}
		if err := out.Close(); err != nil {
			return err
		}
		if err := os.Chmod(full, mode); err != nil {
			return err
		}
		return os.Chtimes(full, h.ModTime, h.ModTime)
	case tar.TypeSymlink:
		return os.Symlink(h.Linkname, full)
	default:
		return fmt.Errorf("%w: unsupported entry type %q for %s", ErrCorrupt, h.Typeflag, rel)
	}
}

// Info is a backup file on disk.
type Info struct {
	Path    string    `json:"path"`
	Bytes   int64     `json:"bytes"`
	ModTime time.Time `json:"created"`
}

// List returns the backups in dir, newest first.
func List(dir string) ([]Info, error) {
	des, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Info{}, nil
	}
	if err != nil {
		return nil, err
	}
	out := []Info{}
	for _, de := range des {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".nbk") {
			continue
		}
		if fi, err := de.Info(); err == nil {
			out = append(out, Info{Path: filepath.Join(dir, de.Name()), Bytes: fi.Size(), ModTime: fi.ModTime()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ModTime.After(out[j].ModTime) })
	return out, nil
}

// Prune deletes backups beyond the retention rules: it always keeps the newest
// keepLast, and additionally anything newer than keepFor (0 = no age rule).
// It never deletes the newest backup. It returns the removed paths.
func Prune(dir string, keepLast int, keepFor time.Duration, now time.Time) ([]string, error) {
	if keepLast < 1 {
		keepLast = 1
	}
	all, err := List(dir)
	if err != nil {
		return nil, err
	}
	var removed []string
	for i, b := range all {
		if i < keepLast {
			continue
		}
		if keepFor > 0 && now.Sub(b.ModTime) < keepFor {
			continue
		}
		if err := os.Remove(b.Path); err != nil {
			return removed, err
		}
		_ = os.Remove(b.Path + ".sha256")
		removed = append(removed, b.Path)
	}
	return removed, nil
}

func sha256Sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
