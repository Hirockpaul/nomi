//go:build linux

package guest

import (
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const guestdPath = "/usr/local/bin/nomi-guestd"

// RunInit is the PID 1 of a Nomi Firecracker computer. It runs in two stages:
//
//	stage 1 (on the shared, read-only base image): mount the data disk, build
//	  an overlayfs (base below, a writable layer on the data disk above), move
//	  the essential mounts into it, pivot_root into it, and re-exec itself;
//	stage 2 (in the overlay root): mount the rest, bring up loopback, start the
//	  unprivileged guest agent, reap orphans, and shut down cleanly when asked.
//
// Because every computer's root is "shared base + its own layer on its data
// disk", creating a computer copies nothing and a checkpoint is just its data disk.
func RunInit(log *slog.Logger) error {
	if os.Getpid() != 1 {
		return fmt.Errorf("init must run as PID 1")
	}
	if os.Getenv(StageEnv) != "2" {
		if err := stage1(log); err != nil {
			return fmt.Errorf("stage 1: %w", err)
		}
		return fmt.Errorf("stage 1 returned without exec")
	}
	return stage2(log)
}

func mountOne(log *slog.Logger, m Mount) error {
	if _, err := os.Stat(m.Target); err != nil {
		_ = os.MkdirAll(m.Target, 0o755)
	}
	if m.Flags&msBind != 0 {
		_ = os.MkdirAll(m.Source, 0o755)
		if err := ownDataDir(m.Source); err != nil {
			log.Warn("chown", "path", m.Source, "err", err)
		}
	}
	if err := unix.Mount(m.Source, m.Target, m.FSType, m.Flags, m.Data); err != nil {
		if err == unix.EBUSY {
			return nil // already mounted
		}
		if m.Optional {
			log.Warn("optional mount failed", "mount", m.String(), "err", err)
			return nil
		}
		return fmt.Errorf("mount %s: %w", m.String(), err)
	}
	if m.Mode != 0 {
		_ = os.Chmod(m.Target, m.Mode)
	}
	return nil
}

func stage1(log *slog.Logger) error {
	for _, m := range Stage1Plan() {
		if err := mountOne(log, m); err != nil {
			return err
		}
	}
	// pivot_root and MS_MOVE refuse to work under shared propagation.
	if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		return fmt.Errorf("make root private: %w", err)
	}
	// The overlay layer is only valid on the base it was built on.
	cmdline, _ := os.ReadFile("/proc/cmdline")
	opts := ParseCmdline(string(cmdline))
	recorded, _ := os.ReadFile(OverlayBaseFile)
	_, upperErr := os.Stat(OverlayUp)
	if OverlayNeedsReset(strings.TrimSpace(string(recorded)), upperErr == nil, opts.Base) {
		log.Info("discarding the overlay layer: it was built on a different base image", "was", strings.TrimSpace(string(recorded)), "now", opts.Base)
		if err := os.RemoveAll(OverlayDir); err != nil {
			return fmt.Errorf("reset overlay: %w", err)
		}
	}
	for _, d := range []string{OverlayUp, OverlayWork, DataMount + "/workspace", DataMount + "/browser"} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("create %s on the data disk: %w", d, err)
		}
	}
	if err := os.WriteFile(OverlayBaseFile, []byte(opts.Base+"\n"), 0o600); err != nil {
		return fmt.Errorf("record overlay base: %w", err)
	}
	for _, d := range []string{DataMount + "/workspace", DataMount + "/browser"} {
		if err := ownDataDir(d); err != nil {
			log.Warn("chown", "path", d, "err", err)
		}
	}
	// A plain view of the base image (without the mounts stacked on it) as the overlay's lower layer.
	for _, d := range []string{LowerBind, NewRoot} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	if err := unix.Mount("/", LowerBind, "", unix.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind base image: %w", err)
	}
	if err := unix.Mount("overlay", NewRoot, "overlay", 0, OverlayOptions(LowerBind, OverlayUp, OverlayWork)); err != nil {
		return fmt.Errorf("mount overlay root: %w", err)
	}
	for _, mp := range MovedMounts() {
		target := NewRoot + mp
		if err := unix.Mount(mp, target, "", unix.MS_MOVE, ""); err != nil {
			return fmt.Errorf("move %s into the new root: %w", mp, err)
		}
	}
	if err := syscall.PivotRoot(NewRoot, NewRoot+OldRoot); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	if err := os.Chdir("/"); err != nil {
		return err
	}
	// Continue as a fresh process image living in the new root.
	env := append(os.Environ(), StageEnv+"=2")
	return syscall.Exec(guestdPath, []string{guestdPath, "init"}, env)
}

func stage2(log *slog.Logger) error {
	// The base image's own root is no longer needed; let go of it.
	if err := unix.Unmount(OldRoot, unix.MNT_DETACH); err != nil {
		log.Warn("could not detach the old root", "err", err)
	}
	for _, m := range Stage2Plan() {
		if err := mountOne(log, m); err != nil {
			log.Error("mount failed", "err", err)
		}
	}
	_ = os.MkdirAll("/tmp/.X11-unix", 0o1777)
	_ = os.Chmod("/tmp/.X11-unix", 0o1777)
	// The unprivileged agent needs /dev/vsock (to learn its CID and listen).
	_ = os.Chmod("/dev/vsock", 0o666)

	cmdline, _ := os.ReadFile("/proc/cmdline")
	opts := ParseCmdline(string(cmdline))
	opts.Broker = brokerAvailable()
	if opts.Broker {
		// The agent's shell must not even see the browser's processes.
		if err := unix.Mount("", "/proc", "", unix.MS_REMOUNT, "hidepid=2"); err != nil {
			log.Warn("could not hide other users' processes", "err", err)
		}
		if err := os.MkdirAll(BrowserRunDir, 0o700); err == nil {
			_ = os.Chown(BrowserRunDir, BrowserUID, BrowserGID)
			_ = os.Chmod(BrowserRunDir, 0o700)
		}
	}
	if opts.Hostname != "" {
		_ = unix.Sethostname([]byte(opts.Hostname))
	}
	if err := loopbackUp(); err != nil {
		log.Warn("could not bring up loopback", "err", err)
	}
	// By default the kernel reboots at once on Ctrl-Alt-Del (the VMM's graceful
	// stop request), skipping any clean shutdown. Turning that off makes the
	// kernel deliver SIGINT to us instead, so we can sync and unmount first.
	if err := unix.Reboot(unix.LINUX_REBOOT_CMD_CAD_OFF); err != nil {
		log.Warn("could not disable Ctrl-Alt-Del reboot", "err", err)
	}

	sigs := make(chan os.Signal, 8)
	signal.Notify(sigs, syscall.SIGCHLD, syscall.SIGINT, syscall.SIGTERM)

	children := map[int]string{}
	spawn := func(kind string) {
		var pid int
		if kind == "agent" {
			pid = startAgent(log, opts)
		} else {
			pid = startBrowser(log, opts)
		}
		children[pid] = kind
	}
	spawn("agent")
	if opts.Broker {
		spawn("browser")
	}
	for sig := range sigs {
		switch sig {
		case syscall.SIGCHLD:
			for { // reap every exited child (we are PID 1)
				var ws unix.WaitStatus
				pid, err := unix.Wait4(-1, &ws, unix.WNOHANG, nil)
				if pid <= 0 || err != nil {
					break
				}
				if kind, ok := children[pid]; ok {
					delete(children, pid)
					log.Warn("guest service exited; restarting", "service", kind, "status", ws.ExitStatus())
					time.Sleep(time.Second)
					spawn(kind)
				}
			}
		case syscall.SIGINT, syscall.SIGTERM:
			log.Info("shutting down")
			_ = unix.Kill(-1, syscall.SIGTERM) // everything else
			time.Sleep(500 * time.Millisecond)
			unix.Sync()
			_ = unix.Unmount("/home/agent/workspace", 0)
			_ = unix.Unmount("/home/agent/browser", 0)
			// The overlay root keeps the data disk busy, so it cannot be unmounted.
			// Make everything read-only instead: the disk is then clean and the
			// next boot has no journal to replay.
			_ = unix.Mount("", "/", "", unix.MS_REMOUNT|unix.MS_RDONLY, "")
			if err := unix.Mount("", DataMount, "", unix.MS_REMOUNT|unix.MS_RDONLY, ""); err != nil {
				log.Warn("could not remount the data disk read-only", "err", err)
			}
			unix.Sync()
			// RESTART, not POWER_OFF: Firecracker has no ACPI power-off. A guest that
			// merely halts leaves the VMM running; a guest reset makes the VMM exit.
			return unix.Reboot(unix.LINUX_REBOOT_CMD_RESTART)
		}
	}
	return nil
}

// chownOnce gives the agent user the persistent directory on first boot.
func chownOnce(dir string) error {
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid == AgentUID {
		return nil
	}
	return os.Chown(dir, AgentUID, AgentGID)
}

func startAgent(log *slog.Logger, o BootOptions) int {
	return startService(log, "serve", "/home/agent/workspace", AgentUID, AgentGID, ChildEnv(o))
}

// startBrowser starts the browser service as its own user.
func startBrowser(log *slog.Logger, o BootOptions) int {
	return startService(log, "browser", BrowserHome, BrowserUID, BrowserGID, BrowserEnv(o))
}

func startService(log *slog.Logger, mode, dir string, uid, gid uint32, env []string) int {
	attr := &os.ProcAttr{
		Env:   env,
		Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
		Dir:   dir,
		Sys: &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: uid, Gid: gid},
			Setsid:     true,
		},
	}
	p, err := os.StartProcess(guestdPath, []string{guestdPath, mode}, attr)
	if err != nil {
		log.Error("cannot start guest service", "mode", mode, "err", err)
		return -1
	}
	_ = p.Release() // the init reaps it with Wait4(-1)
	return p.Pid
}

// brokerAvailable reports whether this image has the browser user, and so runs
// the browser as a separate service. Images built before browser isolation do
// not, and keep the old single-user behaviour.
func brokerAvailable() bool {
	_, err := os.Stat(BrowserHome)
	return err == nil
}

// ownDataDir gives a persistent directory to the right user: the browser
// profile belongs to the browser service when there is one.
func ownDataDir(dir string) error {
	if filepath.Base(dir) == "browser" && brokerAvailable() {
		return chownTree(dir, BrowserUID, BrowserGID, os.Lchown)
	}
	return chownOnce(dir)
}

// browserOwnerMarker records that the browser directory was handed to the
// browser service, so the recursive chown below runs once per computer.
const browserOwnerMarker = ".nomi-owner"

// chownTree hands dir and everything in it to uid:gid (mode 0700 on dir) the
// first time, which migrates computers created before browser isolation.
func chownTree(dir string, uid, gid int, chown func(string, int, int) error) error {
	marker := filepath.Join(dir, browserOwnerMarker)
	if fi, err := os.Stat(marker); err == nil && fi.Mode().IsRegular() {
		return nil
	}
	err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return chown(p, uid, gid)
	})
	if err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(marker, []byte("browser\n"), 0o600); err != nil {
		return err
	}
	return chown(marker, uid, gid)
}

func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	ifr.SetUint16(unix.IFF_UP | unix.IFF_RUNNING)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
}
