// Package firecracker is the microVM runtime. Each agent computer is a
// Firecracker VM with its own kernel, no network device, and three disks:
// a copy of the guest image's root filesystem, a persistent data disk
// (workspace and browser profile), and a small read-only config disk holding
// the agent's egress CA certificate. The only channel between host and guest
// is vsock: the host drives the guest agent over it, and the guest reaches the
// egress proxy over it.
package firecracker

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"time"

	"github.com/Hirockpaul/nomi/internal/guest"
)

// Config configures the runtime.
type Config struct {
	// Dir is Nomi's data directory.
	Dir string
	// Binary and Kernel default to <Dir>/firecracker/bin/firecracker and
	// <Dir>/firecracker/kernel/vmlinux (see scripts/install-firecracker.sh).
	Binary, Kernel string
	// Docker is the docker binary used to build the root filesystem from the
	// guest image ("" disables building; an existing base image is then required).
	Docker string

	MemoryMB int // default 1024
	VCPUs    int // default 2
	DataMB   int // persistent data disk size (sparse), default 4096
	RootfsMB int // root filesystem size, default 2560

	// StopTimeout is how long a graceful shutdown may take before the VM is killed.
	StopTimeout time.Duration
	// UID/GID own the files the runtime creates inside images it builds.
	UID, GID int
}

func (c *Config) defaults() {
	if c.Binary == "" {
		c.Binary = filepath.Join(c.Dir, "firecracker", "bin", "firecracker")
	}
	if c.Kernel == "" {
		c.Kernel = filepath.Join(c.Dir, "firecracker", "kernel", "vmlinux")
	}
	if c.MemoryMB == 0 {
		c.MemoryMB = 1024
	}
	if c.VCPUs == 0 {
		c.VCPUs = 2
	}
	if c.DataMB == 0 {
		c.DataMB = 4096
	}
	if c.RootfsMB == 0 {
		c.RootfsMB = 2560
	}
	if c.StopTimeout == 0 {
		c.StopTimeout = 10 * time.Second
	}
}

// vmConfig is Firecracker's --config-file format (only what Nomi uses).
type vmConfig struct {
	BootSource struct {
		KernelImagePath string `json:"kernel_image_path"`
		BootArgs        string `json:"boot_args"`
	} `json:"boot-source"`
	Drives        []drive `json:"drives"`
	MachineConfig struct {
		VCPUCount  int `json:"vcpu_count"`
		MemSizeMiB int `json:"mem_size_mib"`
	} `json:"machine-config"`
	Vsock struct {
		GuestCID uint32 `json:"guest_cid"`
		UDSPath  string `json:"uds_path"`
	} `json:"vsock"`
}

type drive struct {
	DriveID      string `json:"drive_id"`
	PathOnHost   string `json:"path_on_host"`
	IsRootDevice bool   `json:"is_root_device"`
	IsReadOnly   bool   `json:"is_read_only"`
}

// buildConfig renders the VM definition. There is deliberately no
// "network-interfaces" section: the computer has no network device at all.
// Drive order fixes the guest device names (/dev/vda, vdb, vdc).
func buildConfig(c Config, p paths, st state) ([]byte, error) {
	var v vmConfig
	v.BootSource.KernelImagePath = c.Kernel
	v.BootSource.BootArgs = guest.BootArgs("nomi-"+st.Name, filepath.Base(st.Base), st.Egress)
	if st.Base == "" {
		return nil, fmt.Errorf("computer %q was created by an older Nomi (no shared base image): delete and recreate it (its data is kept)", st.Name)
	}
	v.Drives = []drive{
		// Shared by every computer and never written: all writes go to the overlay on the data disk.
		{DriveID: "rootfs", PathOnHost: st.Base, IsRootDevice: true, IsReadOnly: true},
		{DriveID: "data", PathOnHost: p.data},
		{DriveID: "cfg", PathOnHost: p.cfg, IsReadOnly: true},
	}
	v.MachineConfig.VCPUCount = c.VCPUs
	v.MachineConfig.MemSizeMiB = c.MemoryMB
	if st.MemoryMB > 0 {
		v.MachineConfig.MemSizeMiB = st.MemoryMB
	}
	if st.VCPUs > 0 {
		v.MachineConfig.VCPUCount = st.VCPUs
	}
	if st.CID < 3 {
		return nil, fmt.Errorf("invalid guest CID %d", st.CID)
	}
	v.Vsock.GuestCID = st.CID
	v.Vsock.UDSPath = p.vsock
	return json.MarshalIndent(v, "", "  ")
}
