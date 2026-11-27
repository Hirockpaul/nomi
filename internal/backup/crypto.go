// Package backup creates and restores encrypted, verifiable backups of the
// Nomi data directory.
//
// A backup is encrypted to a PUBLIC key kept on this machine (like age or
// restic), so the daemon can back up unattended without holding any secret.
// Only the matching private key, the "backup key" a human keeps OFF this
// machine, can open one. File format:
//
//	"NBK1\n" + one JSON header line + chunked AES-256-GCM stream of gzip(tar)
//
// The data key is random per backup and wrapped with an ephemeral X25519
// exchange against the recipient key. Each 64 KiB chunk is authenticated with a
// counter nonce and a final-chunk flag, so reordering, bit flips and
// truncation are all detected.
package backup

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	fileMagic = "NBK1\n"
	chunkSize = 64 << 10
	keyTag    = "NBK-"
)

var (
	// ErrBadKey means the backup key does not open this backup.
	ErrBadKey = errors.New("this backup key does not open the backup (wrong key, or not a Nomi backup)")
	// ErrCorrupt means the backup is damaged, truncated or has been modified.
	ErrCorrupt = errors.New("backup is corrupt, truncated or was modified")
)

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateKey creates a new backup keypair. The public half is for the machine,
// the private half (printable, shown once) is for the human.
func GenerateKey() (public []byte, private string, err error) {
	k, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, "", err
	}
	return k.PublicKey().Bytes(), formatKey(k.Bytes()), nil
}

func formatKey(raw []byte) string {
	s := b32.EncodeToString(raw)
	var parts []string
	for len(s) > 0 {
		n := 4
		if len(s) < n {
			n = len(s)
		}
		parts = append(parts, s[:n])
		s = s[n:]
	}
	return keyTag + strings.Join(parts, "-")
}

// ParsePrivateKey reads a backup key as printed by GenerateKey (any case or
// spacing).
func ParsePrivateKey(s string) (*ecdh.PrivateKey, error) {
	s = strings.ToUpper(strings.NewReplacer("-", "", " ", "", "\n", "", "\r", "", "\t", "").Replace(s))
	if len(s) == b32.EncodedLen(32)+3 {
		s = strings.TrimPrefix(s, "NBK")
	}
	raw, err := b32.DecodeString(s)
	if err != nil || len(raw) != 32 {
		return nil, errors.New("not a valid backup key (it should look like NBK-XXXX-XXXX-...)")
	}
	return ecdh.X25519().NewPrivateKey(raw)
}

// SaveRecipient writes the public key (not secret) to path.
func SaveRecipient(path string, pub []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(pub)+"\n"), 0o644)
}

// LoadRecipient reads the public key written by SaveRecipient.
func LoadRecipient(path string) (*ecdh.PublicKey, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, fmt.Errorf("unreadable backup recipient key: %w", err)
	}
	return ecdh.X25519().NewPublicKey(raw)
}

type header struct {
	Version int    `json:"v"`
	Created string `json:"created"`
	Eph     string `json:"eph"`
	Nonce   string `json:"nonce"`
	Wrapped string `json:"wrapped"`
}

func wrapKEK(shared, eph, recip []byte) []byte {
	h := sha256.New()
	h.Write([]byte("nomi-backup-v1"))
	h.Write(shared)
	h.Write(eph)
	h.Write(recip)
	return h.Sum(nil)
}

func newGCM(key []byte) (cipher.AEAD, error) {
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

func chunkNonce(counter uint64, final bool) []byte {
	n := make([]byte, 12)
	binary.BigEndian.PutUint64(n[3:], counter)
	if final {
		n[0] = 1
	}
	return n
}

// encWriter encrypts everything written to it into w.
type encWriter struct {
	w       io.Writer
	g       cipher.AEAD
	aad     []byte
	buf     []byte
	counter uint64
	closed  bool
}

func newEncWriter(w io.Writer, pub *ecdh.PublicKey, created string) (*encWriter, error) {
	eph, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := eph.ECDH(pub)
	if err != nil {
		return nil, err
	}
	kek := wrapKEK(shared, eph.PublicKey().Bytes(), pub.Bytes())
	dataKey := make([]byte, 32)
	if _, err := rand.Read(dataKey); err != nil {
		return nil, err
	}
	kg, err := newGCM(kek)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, kg.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	h := header{Version: 1, Created: created,
		Eph:     base64.StdEncoding.EncodeToString(eph.PublicKey().Bytes()),
		Nonce:   base64.StdEncoding.EncodeToString(nonce),
		Wrapped: base64.StdEncoding.EncodeToString(kg.Seal(nil, nonce, dataKey, []byte("nomi-backup-key-v1")))}
	hb, _ := json.Marshal(h)
	if _, err := io.WriteString(w, fileMagic); err != nil {
		return nil, err
	}
	if _, err := w.Write(append(hb, '\n')); err != nil {
		return nil, err
	}
	g, err := newGCM(dataKey)
	if err != nil {
		return nil, err
	}
	aad := sha256.Sum256(hb) // binds every chunk to this header
	return &encWriter{w: w, g: g, aad: aad[:]}, nil
}

func (e *encWriter) Write(p []byte) (int, error) {
	n := len(p)
	for len(p) > 0 {
		room := chunkSize - len(e.buf)
		if room > len(p) {
			room = len(p)
		}
		e.buf = append(e.buf, p[:room]...)
		p = p[room:]
		if len(e.buf) == chunkSize {
			if err := e.flush(false); err != nil {
				return 0, err
			}
		}
	}
	return n, nil
}

func (e *encWriter) flush(final bool) error {
	ct := e.g.Seal(nil, chunkNonce(e.counter, final), e.buf, e.aad)
	e.counter++
	e.buf = e.buf[:0]
	var l [4]byte
	binary.BigEndian.PutUint32(l[:], uint32(len(ct)))
	if _, err := e.w.Write(l[:]); err != nil {
		return err
	}
	_, err := e.w.Write(ct)
	return err
}

// Close writes the final chunk. It does not close the underlying writer.
func (e *encWriter) Close() error {
	if e.closed {
		return nil
	}
	e.closed = true
	return e.flush(true)
}

// decReader decrypts a stream produced by encWriter.
type decReader struct {
	r       io.Reader
	g       cipher.AEAD
	aad     []byte
	counter uint64
	buf     []byte
	done    bool
}

func newDecReader(r io.Reader, priv *ecdh.PrivateKey) (*decReader, header, error) {
	var h header
	magic := make([]byte, len(fileMagic))
	if _, err := io.ReadFull(r, magic); err != nil || string(magic) != fileMagic {
		return nil, h, ErrBadKey
	}
	var hb []byte
	one := make([]byte, 1)
	for {
		if _, err := io.ReadFull(r, one); err != nil {
			return nil, h, ErrCorrupt
		}
		if one[0] == '\n' {
			break
		}
		if hb = append(hb, one[0]); len(hb) > 4096 {
			return nil, h, ErrBadKey
		}
	}
	if err := json.Unmarshal(hb, &h); err != nil || h.Version != 1 {
		return nil, h, ErrBadKey
	}
	eph, err1 := base64.StdEncoding.DecodeString(h.Eph)
	nonce, err2 := base64.StdEncoding.DecodeString(h.Nonce)
	wrapped, err3 := base64.StdEncoding.DecodeString(h.Wrapped)
	if err1 != nil || err2 != nil || err3 != nil {
		return nil, h, ErrBadKey
	}
	ephPub, err := ecdh.X25519().NewPublicKey(eph)
	if err != nil {
		return nil, h, ErrBadKey
	}
	shared, err := priv.ECDH(ephPub)
	if err != nil {
		return nil, h, ErrBadKey
	}
	kg, err := newGCM(wrapKEK(shared, eph, priv.PublicKey().Bytes()))
	if err != nil || len(nonce) != kg.NonceSize() {
		return nil, h, ErrBadKey
	}
	dataKey, err := kg.Open(nil, nonce, wrapped, []byte("nomi-backup-key-v1"))
	if err != nil {
		return nil, h, ErrBadKey
	}
	g, err := newGCM(dataKey)
	if err != nil {
		return nil, h, ErrBadKey
	}
	aad := sha256.Sum256(hb)
	return &decReader{r: r, g: g, aad: aad[:]}, h, nil
}

func (d *decReader) Read(p []byte) (int, error) {
	for len(d.buf) == 0 {
		if d.done {
			return 0, io.EOF
		}
		var l [4]byte
		if _, err := io.ReadFull(d.r, l[:]); err != nil {
			return 0, ErrCorrupt // ended before the final chunk: truncated
		}
		n := binary.BigEndian.Uint32(l[:])
		if n < uint32(d.g.Overhead()) || n > chunkSize+uint32(d.g.Overhead()) {
			return 0, ErrCorrupt
		}
		ct := make([]byte, n)
		if _, err := io.ReadFull(d.r, ct); err != nil {
			return 0, ErrCorrupt
		}
		// Try as an ordinary chunk first; a chunk is final only if it
		// authenticates with the final flag.
		pt, err := d.g.Open(nil, chunkNonce(d.counter, false), ct, d.aad)
		if err != nil {
			pt, err = d.g.Open(nil, chunkNonce(d.counter, true), ct, d.aad)
			if err != nil {
				return 0, ErrCorrupt
			}
			d.done = true
			var extra [1]byte
			if n, _ := d.r.Read(extra[:]); n != 0 {
				return 0, ErrCorrupt // data after the final chunk
			}
		}
		d.counter++
		d.buf = pt
	}
	n := copy(p, d.buf)
	d.buf = d.buf[n:]
	return n, nil
}
