// Command nomi-guestd is the Nomi guest agent. It runs inside the guest
// computer and is reached only through the runtime transport (never the network).
//
//	nomi-guestd serve          run the agent (container entrypoint)
//	nomi-guestd call <method>  send stdin as a request to the local agent
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/Hirockpaul/nomi/internal/guest"
)

const (
	display = ":99"
	workdir = "/home/agent/workspace"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: nomi-guestd serve | call <method>")
		os.Exit(2)
	}
	switch os.Args[1] {
	case "init":
		log := slog.New(slog.NewTextHandler(os.Stderr, nil))
		if err := guest.RunInit(log); err != nil {
			log.Error("init failed", "err", err)
			select {} // PID 1 must never exit
		}
	case "browser":
		if err := browserService(); err != nil {
			fmt.Fprintln(os.Stderr, "nomi-guestd browser:", err)
			os.Exit(1)
		}
	case "serve":
		if err := serve(); err != nil {
			fmt.Fprintln(os.Stderr, "nomi-guestd:", err)
			os.Exit(1)
		}
	case "stream":
		if len(os.Args) != 4 {
			fmt.Fprintln(os.Stderr, "usage: nomi-guestd stream <path> <query>")
			os.Exit(2)
		}
		os.Exit(streamMain(os.Args[2], os.Args[3]))
	case "call":
		if len(os.Args) != 3 {
			fmt.Fprintln(os.Stderr, "usage: nomi-guestd call <method>")
			os.Exit(2)
		}
		code, err := guest.Call(context.Background(), guest.SocketPath, os.Args[2], os.Stdin, os.Stdout)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if code/100 != 2 {
			os.Exit(3) // body (an ErrorResponse) is already on stdout
		}
	default:
		fmt.Fprintln(os.Stderr, "unknown command:", os.Args[1])
		os.Exit(2)
	}
}

func serve() error {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	extraEnv := setupCA(log)

	srv := guest.NewServer(log, workdir, display)
	srv.ExtraEnv = extraEnv

	if os.Getenv(guest.BrokerEnv) != "1" {
		// No separate browser service in this image: run the display and the
		// browser here, as the agent user (Docker computers, older images).
		go supervise(ctx, log, nil, "Xvfb", display, "-screen", "0", "1280x800x24", "-nolisten", "tcp")
		go func() {
			time.Sleep(time.Second) // give Xvfb a moment
			superviseBrowser(ctx, log, srv, browserArgs())
		}()
	}

	if os.Getenv("NOMI_VSOCK") == "1" { // Firecracker computer: the host connects over vsock
		ln, err := guest.ListenVsock(guest.VsockControlPort)
		if err != nil {
			return fmt.Errorf("vsock listen: %w", err)
		}
		go func() {
			if err := srv.ServeListener(ctx, ln); err != nil {
				log.Error("vsock server stopped", "err", err)
			}
		}()
		if os.Getenv("HTTP_PROXY") == "http://"+guest.LocalProxyAddr {
			pl, err := net.Listen("tcp", guest.LocalProxyAddr)
			if err != nil {
				return fmt.Errorf("proxy bridge: %w", err)
			}
			go func() {
				dial := func(c context.Context) (net.Conn, error) { return guest.DialHost(c, guest.VsockProxyPort) }
				if err := guest.BridgeProxy(ctx, pl, dial); err != nil {
					log.Error("proxy bridge stopped", "err", err)
				}
			}()
		}
	}
	return srv.Serve(ctx, guest.SocketPath)
}

// supervise restarts a helper process until ctx ends. Failures are logged only:
// exec stays usable even when the display stack is broken.
func supervise(ctx context.Context, log *slog.Logger, before func(), name string, args ...string) {
	for ctx.Err() == nil {
		if before != nil {
			before()
		}
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = append(os.Environ(), "DISPLAY="+display)
		cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
		err := cmd.Run()
		log.Warn("helper exited", "name", name, "err", err)
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
		}
	}
}

// browserArgs is the Chromium command line: DevTools over a pipe (no TCP port),
// the persistent profile, and the proxy bridge when egress is on.
func browserArgs() []string {
	args := []string{"--no-sandbox", "--disable-gpu", "--no-first-run", "--disable-background-networking", "--disable-component-update", "--disable-sync", "--disable-default-apps", "--no-pings", "--disable-session-crashed-bubble", "--hide-crash-restore-bubble",
		"--remote-debugging-pipe",
		"--user-data-dir=/home/agent/browser", "about:blank"}
	if px := os.Getenv("HTTP_PROXY"); px != "" {
		args = append([]string{"--proxy-server=" + px}, args...)
	}
	return args
}

// browserService is the browser service (nomi-guestd browser), run by the init
// as its own user. It owns the display and Chromium and answers only the host
// over vsock, so nothing the agent's shell can reach leads to the browser.
func browserService() error {
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	xauth := filepath.Join(guest.BrowserRunDir, "Xauthority")
	host, _ := os.Hostname()
	if err := guest.WriteXauthority(xauth, host, strings.TrimPrefix(display, ":")); err != nil {
		return err
	}
	_ = os.Setenv("XAUTHORITY", xauth)
	importCAToNSS(log, guest.BrowserHome+"/.pki/nssdb")

	go supervise(ctx, log, nil, "Xvfb", display, "-auth", xauth, "-screen", "0", "1280x800x24", "-nolisten", "tcp")
	srv := guest.NewBrowserServer(log, display, xauth)
	go func() {
		time.Sleep(time.Second)
		superviseBrowser(ctx, log, srv, browserArgs())
	}()

	ln, err := guest.ListenVsock(guest.VsockBrowserPort)
	if err != nil {
		return fmt.Errorf("vsock listen: %w", err)
	}
	return srv.ServeListener(ctx, guest.HostOnly(ln, guest.IsVsockHost))
}

// superviseBrowser runs Chromium until ctx ends, restarting it when it exits. Its
// DevTools pipe (fd 3: commands in, fd 4: replies out) is handed to srv on each
// start, so the guest agent is the only process holding the debugging channel.
func superviseBrowser(ctx context.Context, log *slog.Logger, srv *guest.Server, args []string) {
	for ctx.Err() == nil {
		clearStaleBrowserLocks()
		cmdR, cmdW, err1 := os.Pipe() // we write, Chromium reads (fd 3)
		repR, repW, err2 := os.Pipe() // Chromium writes (fd 4), we read
		if err1 != nil || err2 != nil {
			log.Warn("could not create the browser pipes", "err", errors.Join(err1, err2))
			time.Sleep(3 * time.Second)
			continue
		}
		cmd := exec.CommandContext(ctx, "chromium", args...)
		cmd.Env = append(os.Environ(), "DISPLAY="+display)
		cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
		cmd.ExtraFiles = []*os.File{cmdR, repW}
		err := cmd.Start()
		cmdR.Close() // the child has its own copies
		repW.Close()
		if err == nil {
			srv.AttachBrowser(repR, cmdW)
			err = cmd.Wait()
			srv.DetachBrowser()
		} else {
			cmdW.Close()
			repR.Close()
		}
		log.Warn("helper exited", "name", "chromium", "err", err)
		select {
		case <-ctx.Done():
		case <-time.After(3 * time.Second):
		}
	}
}

// clearStaleBrowserLocks removes Chromium's profile lock files. They embed the
// hostname and pid of the process that held the profile; after a rollback,
// restore or crash they are stale and make Chromium refuse to open a window.
// Safe because this supervisor is the only thing that starts Chromium, one at a time.
func clearStaleBrowserLocks() {
	for _, f := range []string{"SingletonLock", "SingletonCookie", "SingletonSocket"} {
		_ = os.Remove("/home/agent/browser/" + f)
	}
}

// setupCA makes the guest trust the agent's Nomi egress CA (public certificate
// only; the key never enters the guest). It builds a CA bundle for command-line
// tools and imports the CA into the NSS database Chromium uses. It returns
// environment variables for commands; failures are logged, never fatal, and
// leave the guest simply not trusting intercepted hosts.
func setupCA(log *slog.Logger) []string {
	if _, err := os.Stat(guest.CACertPath); err != nil {
		return nil // credential injection is not set up for this computer
	}
	if err := guest.BuildCABundle(guest.SystemBundle, guest.CACertPath, guest.CABundlePath); err != nil {
		log.Warn("could not build CA bundle", "err", err)
		return nil
	}
	importCAToNSS(log, guest.NSSDBDir)
	return guest.CAEnv(guest.CABundlePath, guest.CACertPath)
}

// streamMain bridges stdin/stdout to a framed stream on the local agent socket.
// It first prints one status line ("OK" or "ERR <http status> <message>") so the
// host can tell a refusal from a live session, then copies bytes both ways until
// either side closes. Used by runtimes that reach the guest through exec pipes.
func streamMain(path, rawQuery string) int {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		fmt.Println("ERR 400 invalid query")
		return 3
	}
	conn, err := net.Dial("unix", guest.SocketPath)
	if err != nil {
		fmt.Println("ERR 503 guest agent unreachable")
		return 3
	}
	defer conn.Close()
	rwc, err := guest.OpenStream(conn, path, q)
	if err != nil {
		status, msg := 502, err.Error()
		var se *guest.StreamError
		if errors.As(err, &se) {
			status, msg = se.Status, strings.ReplaceAll(se.Msg, "\n", " ")
		}
		fmt.Printf("ERR %d %s\n", status, msg)
		return 3
	}
	fmt.Println("OK")
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(rwc, os.Stdin); done <- struct{}{} }()
	go func() { _, _ = io.Copy(os.Stdout, rwc); done <- struct{}{} }()
	<-done // either side closing ends the session
	return 0
}

// importCAToNSS adds the Nomi egress CA to the NSS database in dir, which is
// where the Chromium of the user whose home contains it looks.
func importCAToNSS(log *slog.Logger, dir string) {
	if _, err := os.Stat(guest.CACertPath); err != nil {
		return // credential injection is not set up for this computer
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	db := "sql:" + dir
	if _, err := os.Stat(dir + "/cert9.db"); err != nil {
		_ = exec.Command("certutil", "-d", db, "-N", "--empty-password").Run()
	}
	_ = exec.Command("certutil", "-d", db, "-D", "-n", "nomi-egress").Run() // replace any older copy
	if out, err := exec.Command("certutil", "-d", db, "-A", "-t", "C,,", "-n", "nomi-egress", "-i", guest.CACertPath).CombinedOutput(); err != nil {
		log.Warn("could not import CA into the browser trust store", "err", err, "out", string(out))
	}
}
