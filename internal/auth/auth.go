// Package auth separates what a human administrator may do from what an AI
// agent may do. It does NOT trust any header: authority comes only from a
// credential the daemon can verify.
//
//   - The administrator proves themselves with a passphrase (stored only as an
//     argon2id hash) and gets a short-lived session token.
//   - Each agent gets its own token, scoped to that one agent. Only a hash is
//     stored; the token is shown once, when it is created.
//
// Until an administrator passphrase is set the daemon runs in legacy mode
// (see Configured), which keeps older setups working but gives no separation.
package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

// Token prefixes make a credential's kind visible (and greppable in leaks).
const (
	PrefixAgent   = "nmi_a_"
	PrefixSession = "nmi_s_"
)

// Defaults for session lifetime.
const (
	DefaultIdle     = 15 * time.Minute
	DefaultAbsolute = 8 * time.Hour
	MinPassphrase   = 12
)

var (
	ErrNotConfigured    = errors.New("no administrator passphrase is set")
	ErrAlreadyConfigure = errors.New("an administrator passphrase is already set")
	ErrBadPassphrase    = errors.New("incorrect passphrase")
	ErrWeakPassphrase   = fmt.Errorf("passphrase must be at least %d characters and not trivially repetitive", MinPassphrase)
	ErrRateLimited      = errors.New("too many failed attempts; wait a minute and try again")
	ErrNoSuchToken      = errors.New("no such token")
)

// Kind says what a credential grants.
type Kind int

const (
	KindNone Kind = iota
	KindAdmin
	KindAgent
)

// Principal is who a request is from, as proven by its credential.
type Principal struct {
	Kind    Kind
	Agent   string // for KindAgent: the one computer this token may act on
	TokenID string // for KindAgent
}

// TokenInfo describes an agent token without revealing it.
type TokenInfo struct {
	ID       string    `json:"id"`
	Agent    string    `json:"agent"`
	Label    string    `json:"label,omitempty"`
	Created  time.Time `json:"created"`
	LastUsed time.Time `json:"last_used,omitempty"`
}

type tokenRecord struct {
	TokenInfo
	Hash string `json:"hash"` // sha256 of the token, hex
}

type adminRecord struct {
	Version int    `json:"version"`
	Salt    string `json:"salt"`
	Hash    string `json:"hash"`
	Time    uint32 `json:"time"`
	Memory  uint32 `json:"memory_kib"`
	Threads uint8  `json:"threads"`
}

type session struct {
	created, lastSeen time.Time
}

// Service is the credential store and verifier.
type Service struct {
	dir string
	// Argon2id cost. Tests lower it; production keeps the defaults.
	Time    uint32
	Memory  uint32
	Threads uint8
	// IdleTimeout and AbsoluteTimeout bound admin sessions.
	IdleTimeout     time.Duration
	AbsoluteTimeout time.Duration
	Now             func() time.Time

	mu       sync.Mutex
	admin    *adminRecord
	sessions map[string]*session // key: sha256(token) hex
	tokens   map[string]*tokenRecord
	lastUsed map[string]time.Time // token id -> last use (memory only)
	failures []time.Time
}

// Open loads (or starts empty) the credential store in dir.
func Open(dir string) (*Service, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Service{
		dir: dir, Time: 3, Memory: 64 * 1024, Threads: 2,
		IdleTimeout: DefaultIdle, AbsoluteTimeout: DefaultAbsolute, Now: time.Now,
		sessions: map[string]*session{}, tokens: map[string]*tokenRecord{}, lastUsed: map[string]time.Time{},
	}
	if b, err := os.ReadFile(s.adminPath()); err == nil {
		var a adminRecord
		if err := json.Unmarshal(b, &a); err != nil {
			return nil, fmt.Errorf("corrupt %s: %w", s.adminPath(), err)
		}
		s.admin = &a
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if b, err := os.ReadFile(s.tokensPath()); err == nil {
		var list []*tokenRecord
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, fmt.Errorf("corrupt %s: %w", s.tokensPath(), err)
		}
		for _, t := range list {
			s.tokens[t.Hash] = t
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return s, nil
}

func (s *Service) adminPath() string  { return filepath.Join(s.dir, "admin.json") }
func (s *Service) tokensPath() string { return filepath.Join(s.dir, "tokens.json") }

// Configured reports whether an administrator passphrase exists. When it does,
// every request must carry a credential.
func (s *Service) Configured() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.admin != nil
}

func writeAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func randomToken(prefix string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	return prefix + base64.RawURLEncoding.EncodeToString(raw), nil
}

func hashToken(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// CheckPassphrase enforces a minimum quality.
func CheckPassphrase(p string) error {
	if len([]rune(p)) < MinPassphrase {
		return ErrWeakPassphrase
	}
	distinct := map[rune]bool{}
	for _, r := range p {
		distinct[r] = true
	}
	if len(distinct) < 5 {
		return ErrWeakPassphrase
	}
	return nil
}

func (s *Service) derive(pass string, salt []byte, t, m uint32, th uint8) []byte {
	return argon2.IDKey([]byte(pass), salt, t, m, th, 32)
}

// InitAdmin sets the administrator passphrase for the first time.
func (s *Service) InitAdmin(passphrase string) error {
	if err := CheckPassphrase(passphrase); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.admin != nil {
		return ErrAlreadyConfigure
	}
	return s.setAdminLocked(passphrase)
}

func (s *Service) setAdminLocked(passphrase string) error {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return err
	}
	a := &adminRecord{Version: 1, Salt: hex.EncodeToString(salt), Time: s.Time, Memory: s.Memory, Threads: s.Threads}
	a.Hash = hex.EncodeToString(s.derive(passphrase, salt, a.Time, a.Memory, a.Threads))
	b, _ := json.MarshalIndent(a, "", "  ")
	if err := writeAtomic(s.adminPath(), b); err != nil {
		return err
	}
	s.admin = a
	s.sessions = map[string]*session{} // a new passphrase signs everyone out
	return nil
}

func (s *Service) verifyLocked(passphrase string) bool {
	if s.admin == nil {
		return false
	}
	salt, err1 := hex.DecodeString(s.admin.Salt)
	want, err2 := hex.DecodeString(s.admin.Hash)
	if err1 != nil || err2 != nil {
		return false
	}
	got := s.derive(passphrase, salt, s.admin.Time, s.admin.Memory, s.admin.Threads)
	return subtle.ConstantTimeCompare(got, want) == 1
}

// rateLimitedLocked prunes old failures and reports whether logins are blocked.
func (s *Service) rateLimitedLocked() bool {
	cut := s.Now().Add(-time.Minute)
	kept := s.failures[:0]
	for _, t := range s.failures {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	s.failures = kept
	return len(s.failures) >= 5
}

// Login verifies the passphrase and returns a new session token. After five
// failures in a minute further attempts are refused until the window passes.
func (s *Service) Login(passphrase string) (token string, expires time.Time, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.admin == nil {
		return "", time.Time{}, ErrNotConfigured
	}
	if s.rateLimitedLocked() {
		return "", time.Time{}, ErrRateLimited
	}
	if !s.verifyLocked(passphrase) {
		s.failures = append(s.failures, s.Now())
		return "", time.Time{}, ErrBadPassphrase
	}
	s.failures = nil
	return s.newSessionLocked()
}

func (s *Service) newSessionLocked() (string, time.Time, error) {
	tok, err := randomToken(PrefixSession)
	if err != nil {
		return "", time.Time{}, err
	}
	now := s.Now()
	s.sessions[hashToken(tok)] = &session{created: now, lastSeen: now}
	return tok, now.Add(s.IdleTimeout), nil
}

// StartSession creates a session without a passphrase check. It is only for
// the one-time bootstrap right after InitAdmin.
func (s *Service) StartSession() (string, time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.admin == nil {
		return "", time.Time{}, ErrNotConfigured
	}
	return s.newSessionLocked()
}

// ChangePassphrase replaces the administrator passphrase and ends all sessions.
func (s *Service) ChangePassphrase(oldPass, newPass string) error {
	if err := CheckPassphrase(newPass); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.admin == nil {
		return ErrNotConfigured
	}
	if s.rateLimitedLocked() {
		return ErrRateLimited
	}
	if !s.verifyLocked(oldPass) {
		s.failures = append(s.failures, s.Now())
		return ErrBadPassphrase
	}
	return s.setAdminLocked(newPass)
}

// Logout ends a session.
func (s *Service) Logout(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, hashToken(token))
}

// ValidateSession reports whether token is a live admin session, extending its idle time.
func (s *Service) ValidateSession(token string) bool {
	if !strings.HasPrefix(token, PrefixSession) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	h := hashToken(token)
	ss, ok := s.sessions[h]
	if !ok {
		return false
	}
	now := s.Now()
	if now.Sub(ss.lastSeen) > s.IdleTimeout || now.Sub(ss.created) > s.AbsoluteTimeout {
		delete(s.sessions, h)
		return false
	}
	ss.lastSeen = now
	return true
}

// Authenticate turns a bearer credential into a Principal.
func (s *Service) Authenticate(bearer string) (Principal, bool) {
	switch {
	case strings.HasPrefix(bearer, PrefixSession):
		if s.ValidateSession(bearer) {
			return Principal{Kind: KindAdmin}, true
		}
	case strings.HasPrefix(bearer, PrefixAgent):
		s.mu.Lock()
		defer s.mu.Unlock()
		if t, ok := s.tokens[hashToken(bearer)]; ok {
			s.lastUsed[t.ID] = s.Now()
			return Principal{Kind: KindAgent, Agent: t.Agent, TokenID: t.ID}, true
		}
	}
	return Principal{}, false
}

// CreateToken issues a new token for one agent. The token is returned once and
// is not recoverable (only its hash is stored).
func (s *Service) CreateToken(agent, label string) (string, TokenInfo, error) {
	tok, err := randomToken(PrefixAgent)
	if err != nil {
		return "", TokenInfo{}, err
	}
	idRaw := make([]byte, 6)
	if _, err := rand.Read(idRaw); err != nil {
		return "", TokenInfo{}, err
	}
	rec := &tokenRecord{
		TokenInfo: TokenInfo{ID: hex.EncodeToString(idRaw), Agent: agent, Label: label, Created: s.Now().UTC()},
		Hash:      hashToken(tok),
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens[rec.Hash] = rec
	if err := s.saveTokensLocked(); err != nil {
		delete(s.tokens, rec.Hash)
		return "", TokenInfo{}, err
	}
	return tok, rec.TokenInfo, nil
}

func (s *Service) saveTokensLocked() error {
	list := make([]*tokenRecord, 0, len(s.tokens))
	for _, t := range s.tokens {
		list = append(list, t)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Created.Before(list[j].Created) })
	b, _ := json.MarshalIndent(list, "", "  ")
	return writeAtomic(s.tokensPath(), b)
}

// ListTokens returns token metadata, optionally for one agent.
func (s *Service) ListTokens(agent string) []TokenInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []TokenInfo{}
	for _, t := range s.tokens {
		if agent != "" && t.Agent != agent {
			continue
		}
		ti := t.TokenInfo
		ti.LastUsed = s.lastUsed[t.ID]
		out = append(out, ti)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	return out
}

// RevokeToken deletes one token by id.
func (s *Service) RevokeToken(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for h, t := range s.tokens {
		if t.ID == id {
			delete(s.tokens, h)
			delete(s.lastUsed, id)
			return s.saveTokensLocked()
		}
	}
	return ErrNoSuchToken
}

// RevokeAgent deletes every token of an agent (used when the agent is deleted).
func (s *Service) RevokeAgent(agent string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := false
	for h, t := range s.tokens {
		if t.Agent == agent {
			delete(s.tokens, h)
			delete(s.lastUsed, t.ID)
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return s.saveTokensLocked()
}

// SessionCount is the number of live admin sessions (for status output).
func (s *Service) SessionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}
