package guest

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

// Disks a Nomi Firecracker computer boots with, in attach order.
const (
	DevRoot   = "/dev/vda" // base root filesystem, read-only, shared by all computers
	DevData   = "/dev/vdb" // persistent: workspace, browser profile, and the overlay's writable layer
	DevConfig = "/dev/vdc" // read-only: Nomi egress CA certificate
	AgentUID  = 1000
	AgentGID  = 1000
	// The browser service runs as its own user so the agent's shell cannot reach
	// the browser's profile, process or display (docs/BROWSER_ISOLATION.md).
	BrowserUID  = 1001
	BrowserGID  = 1001
	BrowserHome = "/home/browser"
	// BrowserRunDir holds the browser service's X authority file (tmpfs, 0700).
	BrowserRunDir = "/run/nomi-browser"
	// BrokerEnv tells the guest agent the browser service exists, so it does
	// not start its own Xvfb and Chromium.
	BrokerEnv = "NOMI_BROWSER_BROKER"
)

// BootOptions are the nomi.* parameters on the kernel command line.
type BootOptions struct {
	// Base names the base image this computer boots from. The overlay layer on
	// the data disk is only valid on that base (see OverlayNeedsReset).
	Base     string
	Hostname string
	Egress   bool // route HTTP(S) through the proxy bridge
	// Broker is set by the init (not the kernel command line) when this image has
	// the browser user and so runs the browser as a separate service.
	Broker bool
}

// ParseCmdline extracts BootOptions from a kernel command line.
func ParseCmdline(cmdline string) BootOptions {
	var o BootOptions
	for _, f := range strings.Fields(cmdline) {
		k, v, _ := strings.Cut(f, "=")
		switch k {
		case "nomi.hostname":
			o.Hostname = v
		case "nomi.base":
			o.Base = v
		case "nomi.egress":
			o.Egress = v == "1"
		}
	}
	return o
}

// Mount describes one mount the init performs.
type Mount struct {
	Source, Target, FSType string
	Flags                  uintptr
	Data                   string
	Mode                   os.FileMode // 0 = leave as created
	Optional               bool        // a failure is logged, not fatal
}

// Flag values duplicated from golang.org/x/sys/unix so the plans stay
// testable without platform-specific imports.
const (
	msRdonly  = 0x1
	msNosuid  = 0x2
	msNodev   = 0x4
	msNoexec  = 0x8
	msBind    = 0x1000
	msRelatim = 0x200000
)

// Paths used while building the root.
const (
	DataMount   = "/mnt/data" // the data disk (workspace, browser profile, overlay layers)
	OverlayDir  = "/mnt/data/.overlay"
	OverlayUp   = "/mnt/data/.overlay/upper"
	OverlayWork = "/mnt/data/.overlay/work"
	StageDir    = "/run"         // tmpfs used only while switching roots
	LowerBind   = "/run/lower"   // read-only view of the base image
	NewRoot     = "/run/newroot" // the overlay, before pivot_root
	OldRoot     = "/.oldroot"    // where the base image's own root lands (a dir in the base image)
	// StageEnv tells the re-executed init it is already in the new root.
	StageEnv = "NOMI_INIT_STAGE"
)

// OverlayBaseFile records, inside the overlay directory, which base the upper
// layer was built on.
const OverlayBaseFile = OverlayDir + "/BASE"

// OverlayNeedsReset decides whether the writable layer on the data disk must be
// discarded before mounting: it is kept only if it was built on exactly the base
// we are booting now. A layer of unknown origin (no marker) is discarded too,
// because stale files shadowing a different base can break it. The workspace and
// browser profile are separate directories and are never affected.
func OverlayNeedsReset(recorded string, haveUpper bool, wantBase string) bool {
	if !haveUpper {
		return false // first boot: nothing to discard
	}
	return recorded != wantBase
}

// OverlayOptions builds the overlayfs mount options.
func OverlayOptions(lower, upper, work string) string {
	return "lowerdir=" + lower + ",upperdir=" + upper + ",workdir=" + work
}

// Stage1Plan lists the mounts made on the read-only base image, before the
// overlay root exists: just enough to reach the data disk that holds the
// overlay's writable layer.
func Stage1Plan() []Mount {
	return []Mount{
		{Source: "proc", Target: "/proc", FSType: "proc", Flags: msNosuid | msNodev | msNoexec},
		{Source: "sysfs", Target: "/sys", FSType: "sysfs", Flags: msNosuid | msNodev | msNoexec},
		{Source: "devtmpfs", Target: "/dev", FSType: "devtmpfs", Flags: msNosuid, Data: "mode=0755", Optional: true}, // the kernel usually mounted it already
		{Source: "tmpfs", Target: StageDir, FSType: "tmpfs", Flags: msNosuid | msNodev, Data: "size=16m", Mode: 0o755},
		{Source: DevData, Target: DataMount, FSType: "ext4", Flags: msNosuid | msNodev | msRelatim, Mode: 0o755},
	}
}

// MovedMounts are mounts carried into the new root with MS_MOVE (in this order).
func MovedMounts() []string { return []string{"/proc", "/sys", "/dev", DataMount} }

// Stage2Plan lists the mounts made inside the new (overlay) root. The data
// disk, /proc, /sys and /dev were moved in; the rest is created fresh, then the
// persistent directories are bind-mounted where the agent expects them.
func Stage2Plan() []Mount {
	return []Mount{
		{Source: "devpts", Target: "/dev/pts", FSType: "devpts", Flags: msNosuid | msNoexec, Data: "mode=0620,ptmxmode=0666", Mode: 0o755},
		{Source: "tmpfs", Target: "/dev/shm", FSType: "tmpfs", Flags: msNosuid | msNodev, Data: "size=512m", Mode: 0o1777},
		{Source: "tmpfs", Target: "/tmp", FSType: "tmpfs", Flags: msNosuid | msNodev, Data: "size=256m", Mode: 0o1777},
		{Source: "tmpfs", Target: "/run", FSType: "tmpfs", Flags: msNosuid | msNodev, Data: "size=16m", Mode: 0o755},
		{Source: DevConfig, Target: "/etc/nomi-ca", FSType: "ext4", Flags: msRdonly | msNosuid | msNodev | msNoexec, Mode: 0o755, Optional: true},
		{Source: DataMount + "/workspace", Target: "/home/agent/workspace", Flags: msBind},
		{Source: DataMount + "/browser", Target: "/home/agent/browser", Flags: msBind},
	}
}

// ChildEnv is the environment of the unprivileged guest agent the init starts.
func ChildEnv(o BootOptions) []string {
	env := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=/home/agent",
		"LANG=C.UTF-8",
		"NOMI_VSOCK=1",
	}
	if o.Broker {
		env = append(env, BrokerEnv+"=1")
	}
	if o.Egress {
		px := "http://" + LocalProxyAddr
		for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
			env = append(env, k+"="+px)
		}
		env = append(env, "NO_PROXY=localhost,127.0.0.1", "no_proxy=localhost,127.0.0.1")
	}
	sort.Strings(env)
	return env
}

// BrowserEnv is the environment of the browser service: its own home, the proxy
// bridge (the guest agent runs it), and nothing from the agent's environment.
func BrowserEnv(o BootOptions) []string {
	var env []string
	for _, e := range ChildEnv(o) {
		switch {
		case strings.HasPrefix(e, "HOME="):
			env = append(env, "HOME="+BrowserHome)
		case strings.HasPrefix(e, BrokerEnv+"="), strings.HasPrefix(e, "NOMI_VSOCK="):
		default:
			env = append(env, e)
		}
	}
	return env
}

// BootArgs builds the kernel command line for a computer.
func BootArgs(hostname, base string, egress bool) string {
	args := []string{
		"console=ttyS0", "reboot=k", "panic=1", "pci=off", "i8042.noaux", "8250.nr_uarts=1",
		// The base image is mounted READ-ONLY and shared by every computer; the
		// init layers a writable overlay (kept on the data disk) over it.
		"root=" + DevRoot, "rootfstype=ext4", "ro",
		"init=/usr/local/bin/nomi-guestd",
		"nomi.hostname=" + hostname,
		"nomi.base=" + base,
	}
	if egress {
		args = append(args, "nomi.egress=1")
	}
	// Everything after "--" is passed to init as arguments.
	args = append(args, "--", "init")
	return strings.Join(args, " ")
}

func (m Mount) String() string { return fmt.Sprintf("%s -> %s (%s)", m.Source, m.Target, m.FSType) }
