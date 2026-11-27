package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// Tail follows the proxy's events file and calls fn for each new event. The
// read offset is persisted in offsetPath so events are neither lost nor
// replayed across daemon restarts.
func Tail(ctx context.Context, path, offsetPath string, fn func(Event)) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		_ = TailOnce(path, offsetPath, fn)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// TailOnce processes any complete new lines once.
func TailOnce(path, offsetPath string, fn func(Event)) error {
	var off int64
	if b, err := os.ReadFile(offsetPath); err == nil {
		off, _ = strconv.ParseInt(strings.TrimSpace(string(b)), 10, 64)
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if fi.Size() < off {
		off = 0 // file was truncated or replaced
	}
	if _, err := f.Seek(off, io.SeekStart); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(f, 4<<20))
	if err != nil {
		return err
	}
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		return nil // no complete line yet
	}
	for _, line := range bytes.Split(data[:end], []byte{'\n'}) {
		var e Event
		if len(line) > 0 && json.Unmarshal(line, &e) == nil {
			fn(e)
		}
	}
	return os.WriteFile(offsetPath, []byte(strconv.FormatInt(off+int64(end)+1, 10)), 0o600)
}
