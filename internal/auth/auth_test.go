package auth

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const goodPass = "correct horse battery staple"

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newSvc(t *testing.T) (*Service, *clock, string) {
	dir := filepath.Join(t.TempDir(), "auth")
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.Time, s.Memory, s.Threads = 1, 8, 1 // light argon2id for tests
	c := &clock{t: time.Unix(1_700_000_000, 0)}
	s.Now = c.now
	return s, c, dir
}

func TestPassphraseQuality(t *testing.T) {
	for _, bad := range []string{"", "short", "aaaaaaaaaaaaaaaa", "abababababab", "12345678901"} {
		if err := CheckPassphrase(bad); !errors.Is(err, ErrWeakPassphrase) {
			t.Errorf("%q must be refused", bad)
		}
	}
	for _, ok := range []string{goodPass, "tr0ub4dor&3-xyzzy", "пароль-длинный-пример"} {
		if err := CheckPassphrase(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
}

func TestInitOnceAndNothingSecretIsStored(t *testing.T) {
	s, _, dir := newSvc(t)
	if s.Configured() {
		t.Fatal("a new store has no administrator")
	}
	if _, _, err := s.Login(goodPass); !errors.Is(err, ErrNotConfigured) {
		t.Fatalf("got %v", err)
	}
	if err := s.InitAdmin("weak"); !errors.Is(err, ErrWeakPassphrase) {
		t.Fatalf("got %v", err)
	}
	if err := s.InitAdmin(goodPass); err != nil {
		t.Fatal(err)
	}
	if err := s.InitAdmin("another good passphrase!"); !errors.Is(err, ErrAlreadyConfigure) {
		t.Fatalf("a second init must not overwrite the first: %v", err)
	}
	tok, _, err := s.CreateToken("demo", "ci")
	if err != nil {
		t.Fatal(err)
	}
	sessTok, _, _ := s.Login(goodPass)
	for _, f := range []string{"admin.json", "tokens.json"} {
		b, _ := os.ReadFile(filepath.Join(dir, f))
		for _, secret := range []string{goodPass, tok, sessTok, strings.TrimPrefix(tok, PrefixAgent)} {
			if strings.Contains(string(b), secret) {
				t.Fatalf("%s contains a secret in the clear", f)
			}
		}
		if fi, _ := os.Stat(filepath.Join(dir, f)); fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %v", f, fi.Mode().Perm())
		}
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("auth dir mode %v", fi.Mode().Perm())
	}
}

func TestPersistenceAcrossRestart(t *testing.T) {
	s, _, dir := newSvc(t)
	s.InitAdmin(goodPass)
	tok, info, _ := s.CreateToken("demo", "laptop")
	sess, _, _ := s.Login(goodPass)

	s2, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	s2.Time, s2.Memory, s2.Threads = 1, 8, 1
	if !s2.Configured() {
		t.Fatal("administrator lost on restart")
	}
	if _, _, err := s2.Login(goodPass); err != nil {
		t.Fatalf("passphrase must still work after restart: %v", err)
	}
	if p, ok := s2.Authenticate(tok); !ok || p.Kind != KindAgent || p.Agent != "demo" || p.TokenID != info.ID {
		t.Fatalf("agent token lost on restart: %+v %v", p, ok)
	}
	if _, ok := s2.Authenticate(sess); ok {
		t.Fatal("sessions live in memory only: a restart signs everyone out")
	}
}

func TestLoginRateLimitingEvenForTheCorrectPassphrase(t *testing.T) {
	s, c, _ := newSvc(t)
	s.InitAdmin(goodPass)
	for i := 0; i < 5; i++ {
		if _, _, err := s.Login("wrong passphrase " + string(rune('a'+i))); !errors.Is(err, ErrBadPassphrase) {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	if _, _, err := s.Login(goodPass); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("after 5 failures even the right passphrase must be refused (brute-force defence): %v", err)
	}
	c.advance(61 * time.Second)
	if _, _, err := s.Login(goodPass); err != nil {
		t.Fatalf("the window passes: %v", err)
	}
	// a success resets the count
	for i := 0; i < 4; i++ {
		s.Login("nope nope nope nope")
	}
	s.Login(goodPass)
	for i := 0; i < 4; i++ {
		if _, _, err := s.Login("nope nope nope nope"); !errors.Is(err, ErrBadPassphrase) {
			t.Fatalf("%v", err)
		}
	}
	// changing the passphrase is guarded by the same limiter
	s2, _, _ := newSvc(t)
	s2.InitAdmin(goodPass)
	for i := 0; i < 5; i++ {
		s2.ChangePassphrase("wrong wrong wrong", "brand new passphrase 1")
	}
	if err := s2.ChangePassphrase(goodPass, "brand new passphrase 1"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("passwd must not be a way around the limiter: %v", err)
	}
}

func TestSessionLifetime(t *testing.T) {
	s, c, _ := newSvc(t)
	s.InitAdmin(goodPass)
	tok, exp, err := s.Login(goodPass)
	if err != nil || !strings.HasPrefix(tok, PrefixSession) || !exp.Equal(c.t.Add(DefaultIdle)) {
		t.Fatalf("%q %v %v", tok, exp, err)
	}
	// activity keeps a session alive past the idle timeout...
	for i := 0; i < 5; i++ {
		c.advance(10 * time.Minute)
		if !s.ValidateSession(tok) {
			t.Fatalf("an active session must survive (step %d)", i)
		}
	}
	// ...but idleness ends it
	c.advance(DefaultIdle + time.Second)
	if s.ValidateSession(tok) {
		t.Fatal("an idle session must expire")
	}
	// and nothing lasts beyond the absolute limit, however active
	tok, _, _ = s.Login(goodPass)
	born := c.t
	for c.t.Sub(born) < DefaultAbsolute+time.Hour {
		c.advance(5 * time.Minute)
		if !s.ValidateSession(tok) {
			if age := c.t.Sub(born); age < DefaultAbsolute {
				t.Fatalf("expired too early, at %v", age)
			}
			return
		}
	}
	t.Fatal("a session must not outlive the absolute limit")
}

func TestLogoutAndPassphraseChangeEndSessions(t *testing.T) {
	s, _, _ := newSvc(t)
	s.InitAdmin(goodPass)
	a, _, _ := s.Login(goodPass)
	b, _, _ := s.Login(goodPass)
	s.Logout(a)
	if _, ok := s.Authenticate(a); ok {
		t.Fatal("logged-out session still valid")
	}
	if _, ok := s.Authenticate(b); !ok {
		t.Fatal("logout must end only that session")
	}
	if err := s.ChangePassphrase("wrong wrong wrong", "new passphrase number two"); !errors.Is(err, ErrBadPassphrase) {
		t.Fatalf("%v", err)
	}
	if err := s.ChangePassphrase(goodPass, "x"); !errors.Is(err, ErrWeakPassphrase) {
		t.Fatalf("%v", err)
	}
	if err := s.ChangePassphrase(goodPass, "new passphrase number two"); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Authenticate(b); ok {
		t.Fatal("changing the passphrase must sign every session out")
	}
	if _, _, err := s.Login(goodPass); !errors.Is(err, ErrBadPassphrase) {
		t.Fatal("the old passphrase must stop working")
	}
	if _, _, err := s.Login("new passphrase number two"); err != nil {
		t.Fatal(err)
	}
}

func TestAgentTokensAreScopedUniqueAndRevocable(t *testing.T) {
	s, _, _ := newSvc(t)
	s.InitAdmin(goodPass)
	ta, ia, _ := s.CreateToken("alpha", "first")
	tb, _, _ := s.CreateToken("beta", "")
	ta2, _, _ := s.CreateToken("alpha", "second")

	if p, ok := s.Authenticate(ta); !ok || p.Kind != KindAgent || p.Agent != "alpha" {
		t.Fatalf("%+v", p)
	}
	if p, _ := s.Authenticate(tb); p.Agent != "beta" {
		t.Fatalf("a token is bound to exactly one agent: %+v", p)
	}
	if len(ta) < 40 || ta == ta2 || ta == tb {
		t.Fatal("tokens must be long and unique")
	}
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		tok, _, _ := s.CreateToken("alpha", "")
		if seen[tok] {
			t.Fatal("duplicate token")
		}
		seen[tok] = true
	}
	if l := s.ListTokens("beta"); len(l) != 1 || l[0].Agent != "beta" {
		t.Fatalf("%+v", l)
	}
	if err := s.RevokeToken(ia.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Authenticate(ta); ok {
		t.Fatal("a revoked token must stop working immediately")
	}
	if _, ok := s.Authenticate(ta2); !ok {
		t.Fatal("revoking one token must not affect another")
	}
	if err := s.RevokeToken("nonexistent"); !errors.Is(err, ErrNoSuchToken) {
		t.Fatalf("%v", err)
	}
	s.RevokeAgent("alpha")
	if _, ok := s.Authenticate(ta2); ok {
		t.Fatal("deleting an agent revokes all its tokens")
	}
	if _, ok := s.Authenticate(tb); !ok {
		t.Fatal("other agents' tokens must survive")
	}
}

func TestAuthenticateRejectsForgeriesAndConfusion(t *testing.T) {
	s, _, _ := newSvc(t)
	s.InitAdmin(goodPass)
	real, _, _ := s.CreateToken("alpha", "")
	sess, _, _ := s.Login(goodPass)
	body := strings.TrimPrefix(real, PrefixAgent)

	for name, tok := range map[string]string{
		"empty":                   "",
		"garbage":                 "hello",
		"prefix only (agent)":     PrefixAgent,
		"prefix only (session)":   PrefixSession,
		"agent token as session":  PrefixSession + body,
		"session token as agent":  PrefixAgent + strings.TrimPrefix(sess, PrefixSession),
		"unknown agent token":     PrefixAgent + strings.Repeat("A", 43),
		"truncated":               real[:len(real)-3],
		"extended":                real + "x",
		"upper-cased":             strings.ToUpper(real),
		"with whitespace":         " " + real,
		"the raw hash of a token": hashToken(real),
		"bearer word included":    "Bearer " + real,
	} {
		if _, ok := s.Authenticate(tok); ok {
			t.Errorf("%s must not authenticate", name)
		}
	}
	// an agent token must never be accepted as an administrator
	if p, _ := s.Authenticate(real); p.Kind == KindAdmin {
		t.Fatal("an agent token must not carry admin authority")
	}
}
