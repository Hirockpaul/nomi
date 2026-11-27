package guest

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"time"
)

// Call posts body to the local guest agent socket and copies the response to
// out. It returns the HTTP status code. Used by `nomi-guestd call <method>`,
// which nomid runs through the runtime's exec transport.
func Call(ctx context.Context, socket, method string, body io.Reader, out io.Writer) (int, error) {
	hc := &http.Client{
		Timeout: 6 * time.Minute,
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socket)
		}},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://guest/v1/"+method, body)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("guest agent unreachable: %w", err)
	}
	defer resp.Body.Close()
	_, err = io.Copy(out, resp.Body)
	return resp.StatusCode, err
}
