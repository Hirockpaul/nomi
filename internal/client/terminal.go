package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/coder/websocket"

	"github.com/Hirockpaul/nomi/internal/api"
)

// Terminal is an open interactive session with an agent's computer.
type Terminal struct {
	c *websocket.Conn
}

// wsClient has no overall timeout (a terminal may stay open for hours) and
// dials the daemon's unix socket.
func (c *Client) wsClient() *http.Client {
	return &http.Client{Transport: c.http.Transport}
}

// OpenTerminal opens an interactive shell in the agent's computer. Problems
// (agent not running, too many terminals, ...) are returned as errors with the
// daemon's message, before any terminal output exists.
func (c *Client) OpenTerminal(ctx context.Context, name string, cols, rows int, term string) (*Terminal, error) {
	q := url.Values{"cols": {fmt.Sprint(cols)}, "rows": {fmt.Sprint(rows)}}
	if term != "" {
		q.Set("term", term)
	}
	u := "http://nomid/ws/v1/agents/" + url.PathEscape(name) + "/terminal?" + q.Encode()
	dial := func() (*websocket.Conn, *http.Response, error) {
		h := http.Header{}
		if t := c.token(); t != "" {
			h.Set("Authorization", "Bearer "+t)
		}
		return websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: c.wsClient(), HTTPHeader: h})
	}
	conn, resp, err := dial()
	if err != nil && resp != nil && resp.StatusCode == http.StatusUnauthorized && c.Authenticator != nil {
		if tok, aerr := c.Authenticator(ctx); aerr == nil {
			c.setToken(tok)
			conn, resp, err = dial()
		} else {
			return nil, aerr
		}
	}
	if err != nil {
		if resp != nil {
			defer resp.Body.Close()
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			var e struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(body, &e) == nil && e.Error != "" {
				return nil, errors.New(e.Error)
			}
			return nil, fmt.Errorf("terminal: %s", resp.Status)
		}
		if isRefused(err) {
			return nil, ErrNotRunning
		}
		return nil, err
	}
	conn.SetReadLimit(1 << 20)
	return &Terminal{c: conn}, nil
}

func isRefused(err error) bool {
	return err != nil && (errors.Is(err, errConnRefused) || errors.Is(err, errNoEnt))
}

// Resize tells the guest the user's window changed size.
func (t *Terminal) Resize(ctx context.Context, cols, rows int) error {
	b, _ := json.Marshal(api.TerminalControl{Type: "resize", Cols: cols, Rows: rows})
	return t.c.Write(ctx, websocket.MessageText, b)
}

// Close ends the session (the shell is hung up).
func (t *Terminal) Close() error { return t.c.Close(websocket.StatusNormalClosure, "") }

// Run connects in to the shell's input and the shell's output to out, applying
// size changes from resize, until the shell exits (returning its exit code) or
// the connection ends (returning an error).
func (t *Terminal) Run(ctx context.Context, in io.Reader, out io.Writer, resize <-chan [2]int) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	go func() { // user -> shell
		buf := make([]byte, 16<<10)
		for {
			n, err := in.Read(buf)
			if n > 0 {
				if t.c.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	go func() { // window size changes
		for {
			select {
			case sz, ok := <-resize:
				if !ok {
					return
				}
				_ = t.Resize(ctx, sz[0], sz[1])
			case <-ctx.Done():
				return
			}
		}
	}()

	for { // shell -> user
		mt, data, err := t.c.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return 0, errors.New("connection closed")
			}
			return 0, fmt.Errorf("connection lost: %w", err)
		}
		switch mt {
		case websocket.MessageBinary:
			if _, err := out.Write(data); err != nil {
				return 0, err
			}
		case websocket.MessageText:
			var ctl api.TerminalControl
			if json.Unmarshal(data, &ctl) == nil && ctl.Type == "exit" {
				return ctl.Code, nil
			}
		}
	}
}
