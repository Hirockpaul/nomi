package secrets

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

const (
	tmpfsMagic = 0x01021994
	ramfsMagic = 0x858458f6
)

// EnsureRAMDir creates dir (0700) and refuses it unless it is on tmpfs/ramfs,
// so decrypted secrets cannot land on persistent storage.
func EnsureRAMDir(dir string) error {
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
