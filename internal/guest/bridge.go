package guest

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
)

// BridgeProxy accepts connections on ln (normally 127.0.0.1:3128 inside the VM,
// bound by the caller so a bind failure is reported up front) and connects each
// to the host's egress proxy using dial (a vsock connection), copying bytes both ways. This is how a VM with no
// network device reaches the proxy: tools just see an ordinary HTTP proxy on
// localhost.
func BridgeProxy(ctx context.Context, ln net.Listener, dial func(context.Context) (net.Conn, error)) error {
	go func() { <-ctx.Done(); ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go func() {
			defer c.Close()
			up, err := dial(ctx)
			if err != nil {
				return
			}
			defer up.Close()
			var wg sync.WaitGroup
			wg.Add(2)
			cp := func(dst, src net.Conn) {
				defer wg.Done()
				_, _ = io.Copy(dst, src)
				if cw, ok := dst.(interface{ CloseWrite() error }); ok {
					_ = cw.CloseWrite()
				}
			}
			go cp(up, c)
			go cp(c, up)
			wg.Wait()
		}()
	}
}
