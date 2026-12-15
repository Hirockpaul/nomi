package guest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// Server is the guest-side control service.
type Server struct {
	Log     *slog.Logger
	Workdir string
	Display string
	// Xauthority, when set, is the X authority file the display needs (the
	// browser service runs its own authenticated display).
	Xauthority string
	// pipe is the DevTools connection to Chromium (nil while it is down).
	browserMu sync.Mutex
	pipe      *cdpPipe
	actionSem chan struct{} // one browser action at a time
	// ExtraEnv is appended to the environment of commands the guest runs
	// (set at startup, for example to trust the Nomi CA).
	ExtraEnv  []string
	handler   http.Handler
	screenCmd []string
	ptyCount  int32 // open interactive terminals
	// frameCmd builds the command that prints one JPEG of the screen (tests replace it).
	frameCmd    func(quality int) []string
	screenCount int32 // open screen streams
	// xdotool is the input tool (tests replace it); empty means "xdotool".
	xdotool string
}

// NewServer returns a Server working in workdir on the given X display.
func NewServer(log *slog.Logger, workdir, display string) *Server {
	s := &Server{Log: log, Workdir: workdir, Display: display, actionSem: make(chan struct{}, 1),
		screenCmd: []string{"import", "-window", "root", "png:-"},
		frameCmd: func(q int) []string {
			return []string{"import", "-window", "root", "-quality", strconv.Itoa(q), "jpeg:-"}
		}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/ping", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]bool{"ok": true}) })
	mux.HandleFunc("POST /v1/exec", s.exec)
	mux.HandleFunc("POST /v1/screenshot", s.screenshot)
	mux.HandleFunc("POST /v1/files/read", s.fileRead)
	mux.HandleFunc("POST /v1/files/write", s.fileWrite)
	mux.HandleFunc("POST /v1/files/list", s.fileList)
	mux.HandleFunc("POST /v1/browser", s.browser)
	mux.HandleFunc("POST /v1/pty", s.pty)
	mux.HandleFunc("POST /v1/screen", s.screen)
	mux.HandleFunc("POST /v1/input", s.input)
	s.handler = http.MaxBytesHandler(mux, 1<<20)
	return s
}

// NewBrowserServer is the server of the browser service: only the browser,
// screenshot, screen and input endpoints (no exec, files or terminal), on a display
// that needs the given X authority file.
func NewBrowserServer(log *slog.Logger, display, xauthority string) *Server {
	s := NewServer(log, "/home/browser", display)
	s.Xauthority = xauthority
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/ping", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]bool{"ok": true}) })
	mux.HandleFunc("POST /v1/screenshot", s.screenshot)
	mux.HandleFunc("POST /v1/browser", s.browser)
	mux.HandleFunc("POST /v1/screen", s.screen)
	mux.HandleFunc("POST /v1/input", s.input)
	s.handler = http.MaxBytesHandler(mux, 1<<20)
	return s
}

// Handler exposes the HTTP handler (for tests).
func (s *Server) Handler() http.Handler { return s.handler }

// Serve listens on the unix socket until ctx is cancelled.
func (s *Server) Serve(ctx context.Context, path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return err
	}
	return s.ServeListener(ctx, ln)
}

// ServeListener serves the guest API on any listener (unix socket or vsock)
// until ctx is cancelled.
func (s *Server) ServeListener(ctx context.Context, ln net.Listener) error {
	srv := &http.Server{Handler: s.handler, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, c := context.WithTimeout(context.Background(), 3*time.Second)
		defer c()
		_ = srv.Shutdown(sctx)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) exec(w http.ResponseWriter, r *http.Request) {
	var req ExecRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "invalid JSON: "+err.Error())
		return
	}
	if len(req.Argv) == 0 || len(req.Argv) > MaxArgv || req.Argv[0] == "" {
		writeErr(w, 400, "argv must contain 1.."+fmt.Sprint(MaxArgv)+" items with a non-empty program")
		return
	}
	t := req.TimeoutSec
	if t == 0 {
		t = DefaultExecTimeoutSec
	}
	if t < 0 || t > MaxExecTimeoutSec {
		writeErr(w, 400, fmt.Sprintf("timeout_sec must be 1..%d", MaxExecTimeoutSec))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(t)*time.Second)
	defer cancel()

	var out, errb limitedBuffer
	out.max, errb.max = MaxOutputBytes, MaxOutputBytes
	cmd := exec.CommandContext(ctx, req.Argv[0], req.Argv[1:]...)
	cmd.Dir = s.Workdir
	cmd.Env = s.env()
	cmd.Stdout, cmd.Stderr = &out, &errb
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second

	resp := ExecResponse{}
	err := cmd.Run()
	resp.Stdout, resp.Stderr = out.String(), errb.String()
	resp.Truncated = out.truncated || errb.truncated
	var ee *exec.ExitError
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		resp.TimedOut, resp.ExitCode = true, -1
	case errors.As(err, &ee):
		resp.ExitCode = ee.ExitCode()
	case err != nil:
		writeErr(w, 422, err.Error()) // e.g. program not found
		return
	}
	writeJSON(w, 200, resp)
}

func (s *Server) screenshot(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.screenCmd[0], s.screenCmd[1:]...)
	cmd.Env = s.env()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		writeErr(w, 500, fmt.Sprintf("screenshot failed: %v: %s", err, errb.String()))
		return
	}
	writeJSON(w, 200, ScreenshotResponse{PNG: out.Bytes()})
}

// ProxyEnvVars are the only variables passed through from the guest agent's
// own environment to commands it runs (network configuration, no secrets).
var ProxyEnvVars = []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"}

func (s *Server) env() []string {
	env := []string{
		"PATH=/usr/local/bin:/usr/bin:/bin",
		"HOME=/home/agent",
		"LANG=C.UTF-8",
		"DISPLAY=" + s.Display,
	}
	if s.Xauthority != "" {
		env = append(env, "XAUTHORITY="+s.Xauthority)
	}
	for _, k := range ProxyEnvVars {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	return append(env, s.ExtraEnv...)
}

// limitedBuffer keeps at most max bytes. It deliberately does not embed
// bytes.Buffer: a promoted ReadFrom would let io.Copy bypass the limit.
type limitedBuffer struct {
	buf       bytes.Buffer
	max       int
	truncated bool
}

func (b *limitedBuffer) String() string { return b.buf.String() }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	room := b.max - b.buf.Len()
	if room < len(p) {
		b.truncated = true
		if room < 0 {
			room = 0
		}
		p = p[:room]
	}
	b.buf.Write(p)
	return n, nil // never fail the child process on a full buffer
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, ErrorResponse{Error: msg})
}
