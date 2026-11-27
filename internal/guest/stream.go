package guest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
)

// StreamUpgrade is the HTTP Upgrade token for bidirectional streams.
const StreamUpgrade = "nomi-stream"

// StreamError is returned when the guest refuses to open a stream.
type StreamError struct {
	Status int
	Msg    string
}

func (e *StreamError) Error() string { return e.Msg }

type streamConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *streamConn) Read(p []byte) (int, error) { return c.r.Read(p) }

// OpenStream performs the client side of the stream upgrade on conn: it sends
// POST /v1/<path>?<query> asking to switch to the stream protocol, and on
// "101 Switching Protocols" returns the connection (with any bytes the
// response reader had already buffered). Anything else is an error carrying
// the guest's message.
func OpenStream(conn net.Conn, path string, q url.Values) (io.ReadWriteCloser, error) {
	target := "/v1/" + strings.TrimPrefix(path, "/")
	if len(q) > 0 {
		target += "?" + q.Encode()
	}
	req, err := http.NewRequest(http.MethodPost, "http://guest"+target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", StreamUpgrade)
	if err := req.Write(conn); err != nil {
		return nil, err
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, req)
	if err != nil {
		return nil, fmt.Errorf("guest did not answer the stream request: %w", err)
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		var e ErrorResponse
		msg := strings.TrimSpace(string(body))
		if json.Unmarshal(body, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return nil, &StreamError{Status: resp.StatusCode, Msg: msg}
	}
	return &streamConn{Conn: conn, r: br}, nil
}
