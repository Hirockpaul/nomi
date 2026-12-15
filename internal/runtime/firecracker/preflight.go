package firecracker

import (
	"fmt"
	"os"
	"os/exec"

	"github.com/Hirockpaul/nomi/internal/hosttool"
)

// Preflight checks that a computer could be started: the VMM binary, the guest
// kernel, and read/write access to /dev/kvm, with an actionable message for each.
func Preflight(c Config) error {
	c.defaults()
	if _, err := os.Stat(c.Binary); err != nil {
		return fmt.Errorf("firecracker binary not found at %s (run scripts/install-firecracker.sh)", c.Binary)
	}
	if err := exec.Command(c.Binary, "--version").Run(); err != nil {
		return fmt.Errorf("firecracker binary at %s does not run: %w", c.Binary, err)
	}
	if _, err := os.Stat(c.Kernel); err != nil {
		return fmt.Errorf("guest kernel not found at %s (run scripts/install-firecracker.sh)", c.Kernel)
	}
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return fmt.Errorf("/dev/kvm does not exist: virtualization is unavailable (on WSL2 enable nested virtualization)")
		}
		return fmt.Errorf("cannot open /dev/kvm: %w\n  fix: sudo usermod -aG kvm $USER   (then log out and back in; on WSL run `wsl --shutdown` from Windows)", err)
	}
	f.Close()
	if _, err := hosttool.Find("mke2fs"); err != nil {
		return fmt.Errorf("mke2fs not found: install e2fsprogs (needed to create computer disks)")
	}
	return nil
}
