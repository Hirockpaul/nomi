package guest

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Terminal streams carry frames: [type:1][length:4 big-endian][payload].
const (
	FrameData   byte = 0 // raw terminal bytes, either direction
	FrameResize byte = 1 // host -> guest: cols, rows (2 bytes each, big-endian)
	FrameExit   byte = 2 // guest -> host: the shell's exit code (int32)
	FrameImage  byte = 3 // guest -> host: one JPEG picture of the screen (screen streams)

	// MaxFramePayload bounds a single frame, so a peer cannot make us allocate without limit.
	MaxFramePayload = 64 << 10
	// MaxImagePayload bounds a picture frame (a screen JPEG is typically 30-150 KB).
	MaxImagePayload = 4 << 20
)

func maxPayload(typ byte) int {
	if typ == FrameImage {
		return MaxImagePayload
	}
	return MaxFramePayload
}

// WriteFrame writes one frame with a single Write call (callers serialise writes).
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload) > maxPayload(typ) {
		return fmt.Errorf("frame payload of %d bytes exceeds %d", len(payload), maxPayload(typ))
	}
	buf := make([]byte, 5+len(payload))
	buf[0] = typ
	binary.BigEndian.PutUint32(buf[1:5], uint32(len(payload)))
	copy(buf[5:], payload)
	_, err := w.Write(buf)
	return err
}

// ReadFrame reads one frame.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:5])
	if int64(n) > int64(maxPayload(hdr[0])) {
		return 0, nil, fmt.Errorf("frame payload of %d bytes exceeds %d", n, maxPayload(hdr[0]))
	}
	payload := make([]byte, n)
	if _, err := io.ReadFull(r, payload); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return 0, nil, err
	}
	return hdr[0], payload, nil
}

// ResizePayload encodes a terminal size.
func ResizePayload(cols, rows uint16) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint16(b[0:2], cols)
	binary.BigEndian.PutUint16(b[2:4], rows)
	return b
}

// ParseResize decodes a terminal size.
func ParseResize(b []byte) (cols, rows uint16, err error) {
	if len(b) != 4 {
		return 0, 0, errors.New("resize frame must be 4 bytes")
	}
	return binary.BigEndian.Uint16(b[0:2]), binary.BigEndian.Uint16(b[2:4]), nil
}

// ExitPayload encodes an exit code.
func ExitPayload(code int32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, uint32(code))
	return b
}

// ParseExit decodes an exit code.
func ParseExit(b []byte) (int32, error) {
	if len(b) != 4 {
		return 0, errors.New("exit frame must be 4 bytes")
	}
	return int32(binary.BigEndian.Uint32(b)), nil
}
