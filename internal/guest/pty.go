package guest

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/creack/pty"
)

// MaxPTYSessions bounds concurrent interactive shells per computer.
const MaxPTYSessions = 8

var termRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,31}$`)

func parseDim(s string, def, max int) (uint16, error) {
	if s == "" {
		return uint16(def), nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > max {
		return 0, fmt.Errorf("must be between 1 and %d", max)
	}
	return uint16(n), nil
}

// pty runs an interactive shell on a pseudo-terminal and bridges it to the
// caller over the framed stream protocol (see frames.go). The shell runs as the
// guest agent's own user, in the workspace, with the same environment as exec.
func (s *Server) pty(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Upgrade") != StreamUpgrade {
		writeErr(w, http.StatusBadRequest, "this endpoint requires Upgrade: "+StreamUpgrade)
		return
	}
	q := r.URL.Query()
	cols, err := parseDim(q.Get("cols"), 80, 1000)
	if err != nil {
		writeErr(w, 400, "cols "+err.Error())
		return
	}
	rows, err := parseDim(q.Get("rows"), 24, 1000)
	if err != nil {
		writeErr(w, 400, "rows "+err.Error())
		return
	}
	term := q.Get("term")
	if term == "" {
		term = "xterm-256color"
	}
	if !termRe.MatchString(term) {
		writeErr(w, 400, "invalid term")
		return
	}
	if n := atomic.AddInt32(&s.ptyCount, 1); n > MaxPTYSessions {
		atomic.AddInt32(&s.ptyCount, -1)
		writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("at most %d terminals may be open at once", MaxPTYSessions))
		return
	}
	defer atomic.AddInt32(&s.ptyCount, -1)

	shell := "/bin/bash"
	if _, err := os.Stat(shell); err != nil {
		shell = "/bin/sh"
	}
	cmd := exec.Command(shell)
	cmd.Dir = s.Workdir
	cmd.Env = append(s.env(), "TERM="+term, "SHELL="+shell)
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Cols: cols, Rows: rows})
	if err != nil {
		writeErr(w, 500, "cannot start a shell: "+err.Error())
		return
	}
	defer ptmx.Close()

	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		writeErr(w, 500, "connection cannot be upgraded")
		return
	}
	conn, brw, err := hj.Hijack()
	if err != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + StreamUpgrade + "\r\n\r\n"))

	var wmu sync.Mutex // serialises frames written to conn
	send := func(typ byte, p []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		return WriteFrame(conn, typ, p)
	}

	// shell -> caller
	outDone := make(chan struct{})
	go func() {
		defer close(outDone)
		buf := make([]byte, 16<<10)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				if send(FrameData, buf[:n]) != nil {
					return
				}
			}
			if err != nil { // EIO once the shell exits
				return
			}
		}
	}()

	// the shell's exit, reported once all its output was forwarded
	exited := make(chan int32, 1)
	reaped := make(chan struct{}) // closed once the shell has been waited for
	go func() {
		err := cmd.Wait()
		close(reaped)
		code := int32(0)
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = int32(ee.ExitCode())
			if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
				code = 128 + int32(ws.Signal())
			}
		} else if err != nil {
			code = 1
		}
		exited <- code
	}()

	// caller -> shell; ends when the caller goes away
	inDone := make(chan struct{})
	go func() {
		defer close(inDone)
		for {
			typ, payload, err := ReadFrame(brw)
			if err != nil {
				return
			}
			switch typ {
			case FrameData:
				if _, err := ptmx.Write(payload); err != nil {
					return
				}
			case FrameResize:
				if c, r, err := ParseResize(payload); err == nil && c > 0 && r > 0 && c <= 1000 && r <= 1000 {
					_ = pty.Setsize(ptmx, &pty.Winsize{Cols: c, Rows: r})
				}
			}
		}
	}()

	select {
	case code := <-exited:
		select { // let the last output drain
		case <-outDone:
		case <-time.After(2 * time.Second):
		}
		_ = send(FrameExit, ExitPayload(code))
	case <-inDone: // caller disconnected: hang up the shell and everything it started
		killGroup(cmd, reaped)
		<-exited
	}
}

// killGroup hangs up the shell's session, then force-kills stragglers. It only
// ever signals while the shell has not been reaped: once Wait has returned the
// pid may be reused by an unrelated process, and signalling its group would hit
// that innocent process instead.
func killGroup(cmd *exec.Cmd, reaped <-chan struct{}) {
	if cmd.Process == nil || cmd.Process.Pid <= 1 {
		return
	}
	pid := cmd.Process.Pid
	signalGroup := func(sig syscall.Signal) {
		select {
		case <-reaped:
			return // already gone: the number may belong to someone else now
		default:
		}
		_ = syscall.Kill(-pid, sig)
	}
	signalGroup(syscall.SIGHUP)
	time.AfterFunc(2*time.Second, func() { signalGroup(syscall.SIGKILL) })
}

var _ io.Reader = (*os.File)(nil)
