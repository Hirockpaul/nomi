package secrets

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	tmpfsMagic = 0x01021994
	ramfsMagic = 0x858458f6
)

// EnsureRAMDir creates dir (0700) and refuses it unless it is on tmpfs/ramfs,
// so decrypted secrets cannot land on persistent storage.
func EnsureRAMDir(dir string) error {
	if err := recoverForeignOwned(dir, os.Getuid(), fileOwner); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return err
	}
	if st.Type != tmpfsMagic && st.Type != ramfsMagic {
		return fmt.Errorf("%s is not on tmpfs (filesystem type 0x%x): refusing to stage decrypted secrets on persistent storage", dir, st.Type)
	}
	return nil
}

func fileOwner(path string) (int, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return 0, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("no owner information for %s", path)
	}
	return int(st.Uid), nil
}

// recoverForeignOwned handles a stage directory (or its parent) that exists
// but belongs to another user. This happens when a container with a bind mount
// of the stage path was created after the stage was wiped: Docker then creates
// the missing host path as root, and chmod fails for us forever. The directory
// we cannot own is moved aside (we own the directory that holds it) so a fresh
// one can be created. ownerOf is injectable for tests.
func recoverForeignOwned(dir string, uid int, ownerOf func(string) (int, error)) error {
	// The parent first: a foreign parent also makes the child unusable.
	for _, p := range []string{filepath.Dir(dir), dir} {
		owner, err := ownerOf(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return err
		}
		if owner == uid {
			continue
		}
		aside := fmt.Sprintf("%s.foreign-%d", p, time.Now().UnixNano())
		if err := os.Rename(p, aside); err != nil {
			return fmt.Errorf("%s is owned by uid %d (not %d) and could not be moved aside: %w", p, owner, uid, err)
		}
		log.Printf("secrets: %s was owned by uid %d (probably created by Docker); moved it to %s, remove it with sudo when convenient", p, owner, aside)
		return nil // the child went with the parent
	}
	return nil
}
