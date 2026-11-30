package guest

import (
	"net"

	"github.com/mdlayher/vsock"
)

// hostOnlyListener drops every connection that does not come from the host.
// The browser service uses it: the guest's own processes (the agent's shell
// included) must not be able to drive the browser, only the host, which has
// already applied policy and approvals.
type hostOnlyListener struct {
	net.Listener
	isHost func(net.Addr) bool
}

// HostOnly wraps ln so Accept returns only connections for which isHost is true.
func HostOnly(ln net.Listener, isHost func(net.Addr) bool) net.Listener {
	return &hostOnlyListener{Listener: ln, isHost: isHost}
}

func (l *hostOnlyListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.isHost(c.RemoteAddr()) {
			return c, nil
		}
		_ = c.Close()
	}
}

// IsVsockHost reports whether a vsock peer is the host (context id 2).
func IsVsockHost(a net.Addr) bool {
	va, ok := a.(*vsock.Addr)
	return ok && va.ContextID == vsock.Host
}
