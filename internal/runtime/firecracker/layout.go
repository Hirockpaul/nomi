package firecracker

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Hirockpaul/nomi/internal/guest"
	"github.com/Hirockpaul/nomi/internal/runtime"
)

// maxSockPath is a safe limit for unix socket paths (sun_path is 108 bytes).
const maxSockPath = 100

type paths struct {
	dir, rootfs, data, cfg, vsock, proxySock, api, pid, console, vmjson, state, snaps string
}

func (r *Runtime) paths(name string) paths {
	d := filepath.Join(r.cfg.Dir, "vms", name)
	return paths{
		dir: d, rootfs: filepath.Join(d, "rootfs.ext4"), data: filepath.Join(d, "data.ext4"), cfg: filepath.Join(d, "cfg.ext4"),
		vsock:     filepath.Join(d, "vsock.sock"),
		proxySock: filepath.Join(d, fmt.Sprintf("vsock.sock_%d", guest.VsockProxyPort)),
		api:       filepath.Join(d, "fc.sock"), pid: filepath.Join(d, "firecracker.pid"), console: filepath.Join(d, "console.log"),
		vmjson: filepath.Join(d, "vm.json"), state: filepath.Join(d, "state.json"), snaps: filepath.Join(d, "snapshots"),
	}
}

// state is the persistent description of a computer (state.json).
type state struct {
	Name  string `json:"name"`
	Image string `json:"image"`
	// Base is the shared, read-only root filesystem image this computer boots
	// from. Its own writes live in an overlay on the data disk.
	Base     string    `json:"base"`
	CID      uint32    `json:"cid"`
	Created  time.Time `json:"created"`
	Started  bool      `json:"started"`
	Egress   bool      `json:"egress"`
	MemoryMB int       `json:"memory_mb,omitempty"`
	VCPUs    int       `json:"vcpus,omitempty"`
}

func (r *Runtime) loadState(name string) (state, error) {
	var st state
	b, err := os.ReadFile(r.paths(name).state)
	if errors.Is(err, os.ErrNotExist) {
		return st, runtime.ErrNotFound
	}
	if err != nil {
		return st, err
	}
	return st, json.Unmarshal(b, &st)
}

func (r *Runtime) saveState(st state) error {
	p := r.paths(st.Name)
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp := p.state + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p.state)
}

// allocCID returns the lowest guest CID (>= 3) not used by another computer.
func (r *Runtime) allocCID() (uint32, error) {
	used := map[uint32]bool{}
	des, _ := os.ReadDir(filepath.Join(r.cfg.Dir, "vms"))
	for _, de := range des {
		if st, err := r.loadState(de.Name()); err == nil {
			used[st.CID] = true
		}
	}
	for cid := uint32(3); ; cid++ {
		if !used[cid] {
			return cid, nil
		}
	}
}

// pidAlive reports whether the recorded firecracker process for name is running.
func (r *Runtime) pid(name string) (int, bool) {
	b, err := os.ReadFile(r.paths(name).pid)
	if err != nil {
		return 0, false
	}
	var pid int
	if _, err := fmt.Sscanf(string(b), "%d", &pid); err != nil || pid <= 1 {
		return 0, false
	}
	if err := syscall.Kill(pid, 0); err != nil {
		return 0, false
	}
	// guard against pid reuse: it must still be a firecracker process
	cmd, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil || !strings.Contains(strings.ToLower(string(cmd)), "firecracker") {
		return 0, false
	}
	return pid, true
}
