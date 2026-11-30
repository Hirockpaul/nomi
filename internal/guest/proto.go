// Package guest defines the protocol between nomid and nomi-guestd, plus the
// guest-side server and the in-guest "call" client.
package guest

// SocketPath is where nomi-guestd listens inside the guest.
const SocketPath = "/tmp/nomi/guestd.sock"

// vsock ports (Firecracker computers). The host connects to ControlPort on the
// guest (through the VMM's unix socket); the guest connects to ProxyPort on the
// host, which the VMM maps to the egress proxy's unix socket.
const (
	VsockControlPort = 1024
	// VsockBrowserPort serves the browser, screenshot and screen requests from
	// the browser service, which only accepts the host (see HostOnly).
	VsockBrowserPort = 1025
	VsockProxyPort   = 3128
	// LocalProxyAddr is where tools inside the VM find the proxy bridge.
	LocalProxyAddr = "127.0.0.1:3128"
)

// Limits enforced by the guest agent.
const (
	DefaultExecTimeoutSec = 30
	MaxExecTimeoutSec     = 300
	MaxOutputBytes        = 1 << 20 // per stream
	MaxArgv               = 256
)

// ExecRequest runs one program (no shell) in the guest workspace.
type ExecRequest struct {
	Argv       []string `json:"argv"`
	TimeoutSec int      `json:"timeout_sec,omitempty"`
}

// ExecResponse is the result of an ExecRequest.
type ExecResponse struct {
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr"`
	ExitCode  int    `json:"exit_code"`
	TimedOut  bool   `json:"timed_out,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// ScreenshotResponse carries a PNG (base64 in JSON).
type ScreenshotResponse struct {
	PNG []byte `json:"png"`
}

// ErrorResponse is returned with non-2xx statuses.
type ErrorResponse struct {
	Error string `json:"error"`
}

// File operations are confined (lexically) to the guest workspace.
const (
	MaxFileBytes     = 1 << 20
	MaxListEntries   = 1000
	MaxBrowserText   = 100 << 10
	BrowserLoadWaitS = 15
)

type FileReadRequest struct {
	Path string `json:"path"`
}

type FileReadResponse struct {
	Content   string `json:"content"`
	Size      int64  `json:"size"`
	Truncated bool   `json:"truncated,omitempty"`
}

type FileWriteRequest struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Append  bool   `json:"append,omitempty"`
}

type FileWriteResponse struct {
	Bytes int `json:"bytes"`
}

type FileListRequest struct {
	Path string `json:"path"`
}

type FileEntry struct {
	Name  string `json:"name"`
	IsDir bool   `json:"is_dir"`
	Size  int64  `json:"size"`
}

type FileListResponse struct {
	Entries   []FileEntry `json:"entries"`
	Truncated bool        `json:"truncated,omitempty"`
}

// BrowserRequest drives the guest Chromium through the DevTools protocol.
// Actions: navigate (url), text, click (selector), type (selector, text).
type BrowserRequest struct {
	Action   string `json:"action"`
	URL      string `json:"url,omitempty"`
	Selector string `json:"selector,omitempty"`
	Text     string `json:"text,omitempty"`
}

type BrowserResponse struct {
	Result string `json:"result"`
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
}
