// Package audit is an append-only, hash-chained event log. Each event embeds
// the hash of the previous one, so editing or removing an event in the middle
// of the file is detected by Verify. (Truncating the end is not detectable
// without an external anchor; see docs/THREAT_MODEL.md.)
package audit

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sync"
	"time"
)

// Event is one audit record. Never put secret values in Detail.
type Event struct {
	Seq      uint64    `json:"seq"`
	Time     time.Time `json:"time"`
	Actor    string    `json:"actor"` // admin, agent, egress, system
	Agent    string    `json:"agent,omitempty"`
	Action   string    `json:"action"`
	Result   string    `json:"result"` // allowed, denied, approval_requested, approved, rejected, timeout, error
	Detail   string    `json:"detail,omitempty"`
	Approval string    `json:"approval,omitempty"`
	Prev     string    `json:"prev"`
	Hash     string    `json:"hash"`
}

const genesis = "genesis"

// MaxDetail bounds the stored detail text.
const MaxDetail = 300

// Log is an open audit log file.
type Log struct {
	mu   sync.Mutex
	path string
	f    *os.File
	seq  uint64
	prev string
}

// Open opens (creating if needed) the log and positions after the last event.
// It fails if the existing chain is already broken, so tampering is never
// silently extended.
func Open(path string) (*Log, error) {
	l := &Log{path: path, prev: genesis}
	if n, last, err := Verify(path); err != nil {
		return nil, fmt.Errorf("audit log %s failed verification: %w", path, err)
	} else {
		l.seq, l.prev = n, last
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, err
	}
	l.f = f
	return l, nil
}

// Close closes the file.
func (l *Log) Close() error { return l.f.Close() }

func hashOf(e Event) string {
	e.Hash = ""
	b, _ := json.Marshal(e)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Append records an event and returns it (with seq, time and hashes set).
func (l *Log) Append(e Event) (Event, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seq++
	e.Seq, e.Prev = l.seq, l.prev
	if e.Time.IsZero() {
		e.Time = time.Now().UTC()
	}
	e.Detail = Redact(e.Detail)
	e.Hash = hashOf(e)
	b, err := json.Marshal(e)
	if err != nil {
		l.seq--
		return e, err
	}
	if _, err := l.f.Write(append(b, '\n')); err != nil {
		l.seq--
		return e, err
	}
	if err := l.f.Sync(); err != nil {
		return e, err
	}
	l.prev = e.Hash
	return e, nil
}

// Verify checks the whole chain. It returns the event count and last hash.
func Verify(path string) (uint64, string, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, genesis, nil
	}
	if err != nil {
		return 0, "", err
	}
	defer f.Close()
	var n uint64
	prev := genesis
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var e Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return n, prev, fmt.Errorf("line %d: unreadable: %w", n+1, err)
		}
		if e.Seq != n+1 {
			return n, prev, fmt.Errorf("line %d: sequence %d, expected %d (event removed or reordered)", n+1, e.Seq, n+1)
		}
		if e.Prev != prev {
			return n, prev, fmt.Errorf("event %d: chain broken (previous hash mismatch)", e.Seq)
		}
		if hashOf(e) != e.Hash {
			return n, prev, fmt.Errorf("event %d: contents were modified", e.Seq)
		}
		n, prev = e.Seq, e.Hash
	}
	return n, prev, sc.Err()
}

// Read returns events, newest last, optionally filtered by agent, keeping at
// most the last limit events (0 = all).
func Read(path, agent string, limit int) ([]Event, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []Event
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var e Event
		if json.Unmarshal(sc.Bytes(), &e) != nil {
			continue
		}
		if agent != "" && e.Agent != agent {
			continue
		}
		out = append(out, e)
		if limit > 0 && len(out) > limit {
			out = out[1:]
		}
	}
	return out, sc.Err()
}

// Verify checks this log's file.
func (l *Log) Verify() (uint64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, _, err := Verify(l.path)
	return n, err
}

// Path returns the log file path.
func (l *Log) Path() string { return l.path }

var credRe = regexp.MustCompile(`nmi_[as]_[A-Za-z0-9_-]{16,}`)

var schemeRe = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=:-]+`)

var secretRe = regexp.MustCompile(`(?i)((?:authorization|bearer|token|secret|passw(?:or)?d|passwd|api[_-]?key|access[_-]?key|private[_-]?key)["']?\s*[=: ]\s*["']?)[^\s"']+`)

// Redact masks values that follow secret-looking keys, and truncates.
// Best effort only: it cannot recognise every secret.
func Redact(s string) string {
	s = credRe.ReplaceAllString(s, "[REDACTED]")
	s = schemeRe.ReplaceAllString(s, "$1 [REDACTED]")
	s = secretRe.ReplaceAllString(s, "${1}[REDACTED]")
	if len(s) > MaxDetail {
		s = s[:MaxDetail] + "…"
	}
	return s
}
