package guest

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
)

// WriteXauthority writes an X authority file with one fresh MIT-MAGIC-COOKIE-1
// for the local display number (for example "99"), mode 0600. The X server is
// started with -auth on this file, so only a process that can read it (the
// browser service's own user) can connect to the display.
func WriteXauthority(path, host, displayNum string) error {
	cookie := make([]byte, 16)
	if _, err := rand.Read(cookie); err != nil {
		return err
	}
	var b bytes.Buffer
	put := func(data []byte) {
		_ = binary.Write(&b, binary.BigEndian, uint16(len(data)))
		b.Write(data)
	}
	_ = binary.Write(&b, binary.BigEndian, uint16(256)) // FamilyLocal
	put([]byte(host))
	put([]byte(displayNum))
	put([]byte("MIT-MAGIC-COOKIE-1"))
	put(cookie)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b.Bytes(), 0o600); err != nil {
		return fmt.Errorf("write xauthority: %w", err)
	}
	return os.Rename(tmp, path)
}
