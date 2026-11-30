// Package storage archives and restores agent directories (workspace, browser
// profile) for checkpoints, and reports disk usage.
package storage

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Archive writes dir as a gzip-compressed tar to dest and returns its size.
// Only regular files, directories and symlinks are stored; sockets, devices
// and FIFOs are skipped. Ownership is not stored (restores run as the same user).
func Archive(dir, dest string) (int64, error) { return ArchiveFiltered(dir, dest, nil) }

// ArchiveFiltered is Archive, leaving out every path (relative to dir, with
// forward slashes) for which skip returns true. Skipping a directory skips
// everything under it.
func ArchiveFiltered(dir, dest string, skip func(rel string) bool) (int64, error) {
	f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	walkErr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if skip != nil && skip(filepath.ToSlash(rel)) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		mode := info.Mode()
		var link string
		switch {
		case mode.IsRegular(), mode.IsDir():
		case mode&fs.ModeSymlink != 0:
			if link, err = os.Readlink(p); err != nil {
				return err
			}
		default:
			return nil
		}
		h, err := tar.FileInfoHeader(info, link)
		if err != nil {
			return err
		}
		h.Name = filepath.ToSlash(rel)
		if mode.IsDir() {
			h.Name += "/"
		}
		h.Uid, h.Gid, h.Uname, h.Gname = 0, 0, "", ""
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if mode.IsRegular() {
			src, err := os.Open(p)
			if err != nil {
				return err
			}
			_, cerr := io.Copy(tw, io.LimitReader(src, h.Size))
			src.Close()
			return cerr
		}
		return nil
	})
	for _, c := range []func() error{tw.Close, gz.Close, f.Close} {
		if err := c(); walkErr == nil {
			walkErr = err
		}
	}
	if walkErr != nil {
		os.Remove(dest)
		return 0, walkErr
	}
	fi, err := os.Stat(dest)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// Staged is an archive extracted next to its target, ready to be swapped in.
type Staged struct{ tmp, dir string }

// Stage extracts archive into a temporary sibling of dir. Nothing at dir is
// touched until Commit, so a corrupt archive fails safely.
func Stage(archive, dir string) (*Staged, error) {
	tmp := dir + ".restore"
	if err := os.RemoveAll(tmp); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return nil, err
	}
	if err := extract(archive, tmp); err != nil {
		os.RemoveAll(tmp)
		return nil, err
	}
	return &Staged{tmp: tmp, dir: dir}, nil
}

// Abort discards the staged copy.
func (s *Staged) Abort() { os.RemoveAll(s.tmp) }

// Commit replaces dir with the staged copy.
func (s *Staged) Commit() error {
	old := s.dir + ".old"
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	if _, err := os.Lstat(s.dir); err == nil {
		if err := os.Rename(s.dir, old); err != nil {
			return err
		}
	}
	if err := os.Rename(s.tmp, s.dir); err != nil {
		_ = os.Rename(old, s.dir) // put the original back
		return err
	}
	return os.RemoveAll(old)
}

func extract(archive, root string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("read archive: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read archive: %w", err)
		}
		target, err := safeTarget(root, h.Name)
		if err != nil {
			return err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o700); err != nil {
				return err
			}
			if err := os.Chmod(target, fs.FileMode(h.Mode).Perm()|0o700); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fs.FileMode(h.Mode).Perm())
			if err != nil {
				return err
			}
			_, cerr := io.Copy(out, tr)
			if e := out.Close(); cerr == nil {
				cerr = e
			}
			if cerr != nil {
				return cerr
			}
			_ = os.Chtimes(target, h.ModTime, h.ModTime)
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			// Symlink targets are stored verbatim; they only matter inside the
			// guest. Nothing is ever extracted *through* a symlink (safeTarget).
			if err := os.Symlink(h.Linkname, target); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unsupported entry type %q in archive", h.Typeflag)
		}
	}
}

// safeTarget maps an archive entry name to a path under root, rejecting
// absolute names, "..", and any path that passes through a symlink.
func safeTarget(root, name string) (string, error) {
	clean := path.Clean(strings.TrimSuffix(name, "/"))
	if name == "" || path.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, "../") || clean == "." {
		return "", fmt.Errorf("unsafe path in archive: %q", name)
	}
	cur := root
	parts := strings.Split(clean, "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		if i == len(parts)-1 {
			break
		}
		if fi, err := os.Lstat(cur); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
			return "", fmt.Errorf("archive entry %q passes through a symlink", name)
		}
	}
	return cur, nil
}

// DirSize returns the total size in bytes of regular files under dir.
func DirSize(dir string) (int64, error) {
	var n int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n, err
}
