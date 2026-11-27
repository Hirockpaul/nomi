// Package runtime defines the interface between Nomi and a computer runtime
// (Docker for development, Firecracker later). Nothing outside
// internal/runtime/<name> may depend on runtime-specific details.
package runtime

import (
	"context"
	"errors"
	"io"
	"net/url"
	"time"
)

var (
	ErrNotFound = errors.New("computer not found")
	ErrExists   = errors.New("computer already exists")

	// ErrNoSnapshot means the runtime has no snapshot with that id.
	ErrNoSnapshot = errors.New("snapshot not found in runtime")
)

// GuestError is an error reported by the guest agent (e.g. a rejected request).
type GuestError struct{ Msg string }

func (e *GuestError) Error() string { return e.Msg }

// State is a computer's lifecycle state.
type State string

const (
	StateCreated State = "created"
	StateRunning State = "running"
	StateStopped State = "stopped"
)

// Spec describes a computer to create.
type Spec struct {
	Name         string
	Image        string
	WorkspaceDir string // host dir mounted as the guest workspace (persistent)
	BrowserDir   string // host dir mounted as the guest browser profile (persistent)
	MemoryMB     int
	CPUs         int
	// ProxyPort, if non-zero, attaches the computer to the internal agent
	// network and points its HTTP(S) proxy settings at the egress proxy port.
	// Zero means no network at all.
	ProxyPort int
	// CAFile, if set, is mounted read-only into the computer as the Nomi egress
	// CA certificate (public part only).
	CAFile string
}

// EgressSpec describes the egress proxy the runtime must keep running.
type EgressSpec struct {
	Image    string // image containing the nomi-egress binary
	RulesDir string // host dir with rules.json (mounted read-only into the proxy)
	LogsDir  string // host dir the proxy writes events.jsonl into
	// SecretsDir is mounted read-only into the proxy so it can expand
	// {{secret:NAME}} templates. It is never mounted into agent computers.
	SecretsDir string
}

// Computer is a runtime resource.
type Computer struct {
	Name      string
	State     State
	Image     string
	CreatedAt time.Time
	// DiskBytes is the space used by the computer's persistent data, for
	// runtimes whose data does not live in host directories (see Capabilities).
	DiskBytes int64
}

// ComputerStats is a computer's current resource use, as seen from the host.
type ComputerStats struct {
	Name string
	// CPUPercent is CPU time used, as a percentage of ONE core (can exceed 100
	// for a computer with several busy cores).
	CPUPercent float64
	MemBytes   uint64 // memory in use
	MemLimit   uint64 // memory limit/size the computer was given (0 = unknown)
}

// Capabilities describe how a runtime stores persistent data.
type Capabilities struct {
	// HostVolumes means workspace and browser profile are plain host
	// directories (Docker bind mounts), which Nomi archives itself for
	// checkpoints. When false, the runtime keeps them on its own disks and its
	// Snapshot/Restore cover them.
	HostVolumes bool
}

// Runtime manages computers. Names are the agent names (already validated).
type Runtime interface {
	Create(ctx context.Context, spec Spec) (Computer, error)
	Start(ctx context.Context, name string) error
	Stop(ctx context.Context, name string) error
	Delete(ctx context.Context, name string) error
	Inspect(ctx context.Context, name string) (Computer, error)
	List(ctx context.Context) ([]Computer, error)
	// Stream opens a bidirectional stream to a guest endpoint (an HTTP Upgrade
	// to the framed stream protocol, see internal/guest/frames.go). Closing the
	// returned stream ends the guest-side session. A refusal by the guest
	// (bad parameters, too many sessions) comes back as *GuestError.
	Stream(ctx context.Context, name, path string, q url.Values) (io.ReadWriteCloser, error)
	// Call sends one request to the guest agent and returns its raw response.
	Call(ctx context.Context, name, method string, req []byte) ([]byte, error)
	ImageExists(ctx context.Context, image string) (bool, error)
	Capabilities() Capabilities
	// Stats returns resource use of the running computers.
	Stats(ctx context.Context) ([]ComputerStats, error)
	// Purge deletes data a runtime keeps for a deleted computer (its data
	// disk and snapshots). Runtimes with HostVolumes have nothing to do.
	Purge(ctx context.Context, name string) error

	// Pause freezes a running computer (for consistent snapshots); Resume undoes it.
	Pause(ctx context.Context, name string) error
	Resume(ctx context.Context, name string) error
	// Snapshot captures the computer's own disk (not the persistent
	// workspace/browser volumes, which Nomi archives itself).
	Snapshot(ctx context.Context, name, id string) error
	SnapshotExists(ctx context.Context, name, id string) (bool, error)
	DeleteSnapshot(ctx context.Context, name, id string) error
	// EnsureEgress starts the egress proxy if it is not already running and current.
	EnsureEgress(ctx context.Context, spec EgressSpec) error
	// AgentNetwork ensures the agent has its own isolated network (no route
	// out, no route to other agents) that the egress proxy is attached to, and
	// returns that network's CIDR.
	AgentNetwork(ctx context.Context, name string) (subnet string, err error)
	// Restore replaces the computer (stopped) with one built from the snapshot,
	// using spec for mounts and limits.
	Restore(ctx context.Context, spec Spec, id string) error
}
