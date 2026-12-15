// Package doctor checks host capabilities needed by Nomi.
package doctor

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/Hirockpaul/nomi/internal/hosttool"
)

// Level is the outcome of a check.
type Level string

const (
	OK   Level = "ok"
	Warn Level = "warn"
	Fail Level = "fail"
)

// Result is one check outcome.
type Result struct {
	Name   string
	Level  Level
	Detail string
	Hint   string
}

// Run executes all checks for the given data directory. runtimeName is the
// configured runtime: problems with Firecracker are failures only if it is
// the one in use.
func Run(dataDir, runtimeName string) []Result {
	return []Result{
		checkDocker(runtimeName != "firecracker"),
		checkKVM(),
		checkFirecracker(dataDir, runtimeName == "firecracker"),
		checkMke2fs(runtimeName == "firecracker"),
		checkDisk(dataDir),
	}
}

func checkFirecracker(dataDir string, required bool) Result {
	r := Result{Name: "firecr."}
	bin := filepath.Join(dataDir, "firecracker", "bin", "firecracker")
	kernel := filepath.Join(dataDir, "firecracker", "kernel", "vmlinux")
	var missing []string
	for _, f := range []string{bin, kernel} {
		if _, err := os.Stat(f); err != nil {
			missing = append(missing, filepath.Base(f))
		}
	}
	if len(missing) > 0 {
		r.Level, r.Detail = Warn, "not installed ("+strings.Join(missing, ", ")+" missing)"
		r.Hint = "run scripts/install-firecracker.sh to use the microVM runtime"
		if required {
			r.Level = Fail
		}
		return r
	}
	out, err := exec.Command(bin, "--version").Output()
	if err != nil {
		r.Level, r.Detail, r.Hint = Fail, "firecracker binary does not run: "+err.Error(), "reinstall with scripts/install-firecracker.sh"
		return r
	}
	r.Level, r.Detail = OK, strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0]
	return r
}

// checkMke2fs: Firecracker creates each computer's disks with mke2fs (e2fsprogs).
// It is only a failure when Firecracker is the runtime in use. It looks in the
// sbin directories too, as the daemon does.
func checkMke2fs(required bool) Result {
	r := Result{Name: "mke2fs"}
	p, err := hosttool.Find("mke2fs")
	if err != nil {
		r.Level, r.Detail = Warn, "not found"
		r.Hint = "install e2fsprogs (Debian/Ubuntu: sudo apt install e2fsprogs); the Firecracker runtime needs it to create computer disks"
		if required {
			r.Level = Fail
		}
		return r
	}
	r.Level, r.Detail = OK, p
	return r
}

// checkDocker: Docker is required only by the Docker runtime. A Firecracker
// install from the release bundle has its root filesystem prebuilt and needs none.
func checkDocker(required bool) Result {
	r := Result{Name: "docker"}
	level := Warn
	if required {
		level = Fail
	}
	p, err := exec.LookPath("docker")
	if err != nil {
		r.Level, r.Detail, r.Hint = level, "docker not found in PATH", "install Docker (needed for the dev runtime)"
		if !required {
			r.Hint = "not needed for the Firecracker runtime with a prebuilt root filesystem"
		}
		return r
	}
	out, err := exec.Command(p, "version", "--format", "{{.Server.Version}}").Output()
	if err != nil {
		r.Level, r.Detail, r.Hint = level, "docker is installed but the daemon is not reachable", "start Docker and ensure your user can access it"
		return r
	}
	r.Level, r.Detail = OK, "server "+string(trimNL(out))
	return r
}

func checkKVM() Result {
	r := Result{Name: "kvm"}
	fi, err := os.Stat("/dev/kvm")
	if err != nil {
		r.Level, r.Detail, r.Hint = Warn, "/dev/kvm not present", "Firecracker unavailable; Docker dev mode only"
		return r
	}
	_ = fi
	f, err := os.OpenFile("/dev/kvm", os.O_RDWR, 0)
	if err != nil {
		r.Level, r.Detail, r.Hint = Warn, "/dev/kvm exists but is not accessible", "add your user to the kvm group: sudo usermod -aG kvm $USER, then re-login"
		return r
	}
	f.Close()
	r.Level, r.Detail = OK, "/dev/kvm accessible"
	return r
}

func checkDisk(dir string) Result {
	r := Result{Name: "disk"}
	path := dir
	if _, err := os.Stat(path); err != nil {
		path = "/"
		if home, herr := os.UserHomeDir(); herr == nil {
			path = home
		}
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		r.Level, r.Detail = Warn, "cannot read free space: "+err.Error()
		return r
	}
	free := float64(st.Bavail) * float64(st.Bsize) / (1 << 30)
	r.Detail = fmt.Sprintf("%.1f GiB free", free)
	switch {
	case free < 5:
		r.Level, r.Hint = Fail, "need at least 5 GiB free"
	case free < 20:
		r.Level, r.Hint = Warn, "20 GiB or more recommended"
	default:
		r.Level = OK
	}
	return r
}

func trimNL(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}
