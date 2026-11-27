package guest

import (
	"context"
	"net"

	"github.com/mdlayher/vsock"
)

// ListenVsock listens for host connections on a vsock port (inside the VM).
func ListenVsock(port uint32) (net.Listener, error) { return vsock.Listen(port, nil) }

// DialHost connects from inside the VM to a port on the host.
func DialHost(_ context.Context, port uint32) (net.Conn, error) {
	return vsock.Dial(vsock.Host, port, nil)
}
