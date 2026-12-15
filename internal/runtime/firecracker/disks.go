package firecracker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/Hirockpaul/nomi/internal/hosttool"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// copySparse copies src to dst, keeping holes (all-zero 1 MiB blocks are not
// written). Disk images are mostly empty, so this keeps copies and checkpoints
// small and fast. The copy is written to a temporary file and renamed.
func copySparse(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	fail := func(err error) error { out.Close(); os.Remove(tmp); return err }
	if err := out.Truncate(fi.Size()); err != nil {
		return fail(err)
	}
	const block = 1 << 20
	buf := make([]byte, block)
	zero := make([]byte, block)
	size := fi.Size()
	fd := int(in.Fd())

	// copyRange copies [start, end), skipping all-zero blocks.
	copyRange := func(start, end int64) error {
		for off := start; off < end; {
			n := int64(block)
			if end-off < n {
				n = end - off
			}
			m, rerr := in.ReadAt(buf[:n], off)
			if m > 0 && !bytes.Equal(buf[:m], zero[:m]) {
				if _, err := out.WriteAt(buf[:m], off); err != nil {
					return err
				}
			}
			if rerr != nil && !errors.Is(rerr, io.EOF) {
				return rerr
			}
			if m == 0 {
				return nil
			}
			off += int64(m)
		}
		return nil
	}

	// Walk only the extents that hold data (SEEK_DATA/SEEK_HOLE): a 2.5 GB image
	// that is 1 GB full is read as 1 GB, not 2.5 GB. Filesystems without
	// support fall back to reading everything.
	var off int64
	for off < size {
		data, err := unix.Seek(fd, off, unix.SEEK_DATA)
		if err != nil {
			if err == unix.ENXIO { // no more data after off
				break
			}
			if err := copyRange(off, size); err != nil { // unsupported: plain copy
				return fail(err)
			}
			break
		}
		hole, err := unix.Seek(fd, data, unix.SEEK_HOLE)
		if err != nil || hole > size {
			hole = size
		}
		if err := copyRange(data, hole); err != nil {
			return fail(err)
		}
		off = hole
	}
	if err := out.Sync(); err != nil {
		return fail(err)
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

// allocatedBytes is the disk space a (possibly sparse) file really uses.
func allocatedBytes(path string) int64 {
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		return 0
	}
	return st.Blocks * 512
}

// runCmd runs a host tool, finding it on PATH or in the sbin directories (mke2fs
// is in /usr/sbin on Debian, which a normal user's PATH does not include).
func runCmd(ctx context.Context, name string, args ...string) error {
	path, err := hosttool.Find(name)
	if err != nil {
		return fmt.Errorf("%s not found: install e2fsprogs (needed to create computer disks)", name)
	}
	out, err := exec.CommandContext(ctx, path, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

// makeDataDisk creates a sparse ext4 data disk of mb MiB.
func makeDataDisk(ctx context.Context, path string, mb int) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := f.Truncate(int64(mb) << 20); err != nil {
		f.Close()
		os.Remove(path)
		return err
	}
	f.Close()
	// -m 0: no root reserve (the agent is the only user); lazy init keeps it fast.
	if err := runCmd(ctx, "mke2fs", "-t", "ext4", "-F", "-q", "-m", "0", "-L", "nomidata",
		"-E", "lazy_itable_init=1,lazy_journal_init=1", path); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// makeConfigDisk builds the small read-only disk the guest mounts at
// /etc/nomi-ca. It contains only the PUBLIC CA certificate (when given).
func makeConfigDisk(ctx context.Context, path, caFile string) error {
	stage, err := os.MkdirTemp(filepath.Dir(path), ".cfg-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	if caFile != "" {
		b, err := os.ReadFile(caFile)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(stage, "ca.crt"), b, 0o644); err != nil {
			return err
		}
	}
	_ = os.Remove(path)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	f.Truncate(4 << 20)
	f.Close()
	if err := runCmd(ctx, "mke2fs", "-t", "ext4", "-F", "-q", "-m", "0", "-L", "nomicfg", "-d", stage, path); err != nil {
		os.Remove(path)
		return err
	}
	return nil
}

// buildScript is run as root inside the guest image's container to turn the
// exported root filesystem into an ext4 image with correct ownership (which an
// unprivileged host user could not produce).
func buildScript(mb, uid, gid int) string {
	return fmt.Sprintf(`set -e
mkdir /r
tar -x -C /r --exclude='./dev/*' --exclude='./proc/*' --exclude='./sys/*' --exclude='./.dockerenv' \
    --exclude='./etc/hostname' --exclude='./etc/hosts' --exclude='./etc/resolv.conf'
mkdir -p /r/dev /r/proc /r/sys /r/tmp /r/run /r/mnt/data /r/.oldroot /r/etc/nomi-ca /r/home/agent/workspace /r/home/agent/browser
chmod 1777 /r/tmp
mke2fs -t ext4 -F -q -m 0 -L nomiroot -d /r /out/rootfs.ext4 %dM
chown %d:%d /out/rootfs.ext4
`, mb, uid, gid)
}
