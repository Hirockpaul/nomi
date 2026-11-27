package audit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newLog(t *testing.T) (*Log, string) {
	p := filepath.Join(t.TempDir(), "audit.log")
	l, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, p
}

func fill(t *testing.T, l *Log, n int) {
	for i := 0; i < n; i++ {
		if _, err := l.Append(Event{Actor: "agent", Agent: "a", Action: "exec", Result: "allowed", Detail: "ls"}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestChainVerifiesAndSurvivesReopen(t *testing.T) {
	l, p := newLog(t)
	fill(t, l, 5)
	if n, _, err := Verify(p); err != nil || n != 5 {
		t.Fatalf("verify: %d %v", n, err)
	}
	l.Close()
	l2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	e, _ := l2.Append(Event{Actor: "admin", Action: "x", Result: "allowed"})
	if e.Seq != 6 {
		t.Fatalf("seq after reopen: %d", e.Seq)
	}
	if _, _, err := Verify(p); err != nil {
		t.Fatal(err)
	}
}

func TestTamperingIsDetected(t *testing.T) {
	cases := map[string]func(lines []string) []string{
		"modify":  func(l []string) []string { l[1] = strings.Replace(l[1], `"allowed"`, `"denied"`, 1); return l },
		"delete":  func(l []string) []string { return append(l[:1:1], l[2:]...) },
		"reorder": func(l []string) []string { l[1], l[2] = l[2], l[1]; return l },
		"insert":  func(l []string) []string { return append(l[:2:2], append([]string{l[0]}, l[2:]...)...) },
	}
	for name, mut := range cases {
		t.Run(name, func(t *testing.T) {
			l, p := newLog(t)
			fill(t, l, 4)
			l.Close()
			b, _ := os.ReadFile(p)
			lines := strings.Split(strings.TrimSpace(string(b)), "\n")
			os.WriteFile(p, []byte(strings.Join(mut(lines), "\n")+"\n"), 0o600)
			if _, _, err := Verify(p); err == nil {
				t.Fatal("tampering not detected")
			}
			if _, err := Open(p); err == nil {
				t.Fatal("Open must refuse a broken chain")
			}
		})
	}
}

func TestRedaction(t *testing.T) {
	for in, leak := range map[string]string{
		"curl -H 'Authorization: Bearer abc123SECRET' http://x":  "abc123SECRET",
		"export API_KEY=sk-live-999":                             "sk-live-999",
		"mysql --password=hunter2 db":                            "hunter2",
		"token: ghp_abcdef":                                      "ghp_abcdef",
		"NOMI=nmi_a_8f3kD0xQ2mZ9aB7cV1nL5pR6tY4uW3eH0jK8gS2dF1a": "8f3kD0xQ2mZ9aB7cV1nL5pR6tY4uW3eH0jK8gS2dF1a",
		"echo nmi_s_Zk3mP9qL2xV7bN4cR8tY1uW6eH5jD0gA3sF2dK9wQ7":  "Zk3mP9qL2xV7bN4cR8tY1uW6eH5jD0gA3sF2dK9wQ7",
	} {
		out := Redact(in)
		if strings.Contains(out, leak) || !strings.Contains(out, "[REDACTED]") {
			t.Errorf("%q -> %q", in, out)
		}
	}
	if got := Redact("ls -la /tmp"); got != "ls -la /tmp" {
		t.Errorf("benign text changed: %q", got)
	}
	if len(Redact(strings.Repeat("a", 1000))) > MaxDetail+4 {
		t.Error("not truncated")
	}
}

func TestReadFilters(t *testing.T) {
	l, p := newLog(t)
	l.Append(Event{Agent: "a", Action: "1", Result: "allowed"})
	l.Append(Event{Agent: "b", Action: "2", Result: "allowed"})
	l.Append(Event{Agent: "a", Action: "3", Result: "allowed"})
	evs, _ := Read(p, "a", 0)
	if len(evs) != 2 {
		t.Fatalf("%d", len(evs))
	}
	evs, _ = Read(p, "", 2)
	if len(evs) != 2 || evs[1].Action != "3" {
		t.Fatalf("%+v", evs)
	}
}
