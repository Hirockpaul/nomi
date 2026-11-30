package policy

import (
	"strings"
	"testing"
)

func TestMatch(t *testing.T) {
	cases := []struct {
		pat, s string
		want   bool
	}{
		{"exec", "exec", true}, {"exec", "exec2", false},
		{"browser_*", "browser_click", true}, {"browser_*", "exec", false},
		{"rm -r*", "rm -rf /tmp/x", true}, {"rm -r*", "echo rm -rf", false},
		{"*mkfs*", "sudo mkfs.ext4 /dev/x", true},
		{"a*b*c", "aXXbYYc", true}, {"a*b*c", "aXXcYYb", false},
		{"*", "", true}, {"sudo *", "sudo", false}, {"sudo *", "sudo ls", true},
	}
	for _, c := range cases {
		if got := Match(c.pat, c.s); got != c.want {
			t.Errorf("Match(%q,%q)=%v want %v", c.pat, c.s, got, c.want)
		}
	}
}

func TestEvaluateDefaultPolicy(t *testing.T) {
	p := Default()
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		action, arg string
		want        Verdict
	}{
		{"exec", "ls -la", Allow},
		{"exec", "sudo apt install x", Deny},
		{"exec", "rm -rf /home/agent/workspace", Approve},
		{"exec", "rm file.txt", Allow},
		{"read_file", "a.txt", Allow},
		{"rollback", "good", Approve},
		{"browser_navigate", "https://x", Allow},
		{"launch_missiles", "", Deny},
	}
	for _, c := range cases {
		if d := p.Evaluate(c.action, c.arg); d.Verdict != c.want {
			t.Errorf("%s %q: got %v (%s) want %v", c.action, c.arg, d.Verdict, d.Reason, c.want)
		}
	}
}

func TestDenyBeatsApproveAndAllowListRestricts(t *testing.T) {
	p, err := Parse([]byte(`
actions: [exec, read_file]
exec:
  allow: ["git *", "python *"]
  deny: ["git push*"]
approval_required: ["exec:git commit*"]
`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		action, arg string
		want        Verdict
	}{
		{"exec", "git status", Allow},
		{"exec", "git push origin main", Deny},
		{"exec", "git commit -m x", Approve},
		{"exec", "curl http://x", Deny},
		{"write_file", "a", Deny},
		{"read_file", "a", Allow},
	} {
		if d := p.Evaluate(c.action, c.arg); d.Verdict != c.want {
			t.Errorf("%s %q: got %v (%s)", c.action, c.arg, d.Verdict, d.Reason)
		}
	}
}

func TestParseRejectsBadPolicies(t *testing.T) {
	bad := map[string]string{
		"empty":           "",
		"no actions":      "exec: {}\n",
		"unknown key":     "actions: [exec]\nbogus: 1\n",
		"unknown action":  "actions: [telepathy]\n",
		"bad host":        "actions: [exec]\nnetwork:\n  allow: [\"http://evil.com\"]\n",
		"host with slash": "actions: [exec]\nnetwork:\n  allow: [\"a.com/x\"]\n",
		"bad port":        "actions: [exec]\nnetwork:\n  ports: [70000]\n",
		"bad rule":        "actions: [exec]\napproval_required: [\":x\"]\n",
		"yaml error":      "actions: [\n",
	}
	for name, doc := range bad {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	ok := "actions: [exec]\nnetwork:\n  allow: [github.com, \"*.python.org\"]\n  ports: [443]\n"
	if _, err := Parse([]byte(ok)); err != nil {
		t.Fatal(err)
	}
}

func TestStoreFallsBackToDefaultButNeverForInvalidFile(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	p, err := s.Load("a")
	if err != nil || len(p.Actions) != len(AllActions) {
		t.Fatalf("%v", err)
	}
	if _, err := s.Set("a", []byte("actions: [exec]\n")); err != nil {
		t.Fatal(err)
	}
	if p, _ := s.Load("a"); len(p.Actions) != 1 {
		t.Fatal("stored policy not used")
	}
	if _, err := s.Set("a", []byte("actions: [nope]\n")); err == nil {
		t.Fatal("invalid policy accepted")
	}
	// a corrupted file on disk must be an error, not a silent fall back to Default
	if err := writeFile(s.path("b"), "actions: [\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load("b"); err == nil || !strings.Contains(err.Error(), "policy") {
		t.Fatalf("got %v", err)
	}
	s.Remove("a")
	if p, _ := s.Load("a"); len(p.Actions) != len(AllActions) {
		t.Fatal("removed policy should revert to default")
	}
}

func TestInjectRulesValidation(t *testing.T) {
	base := "actions: [exec]\nnetwork:\n  allow: [api.github.com, \"*.example.com\"]\n  inject:\n"
	ok := base + "    - {host: api.github.com, header: Authorization, value: \"Bearer {{secret:GITHUB_TOKEN}}\"}\n"
	p, err := Parse([]byte(ok))
	if err != nil {
		t.Fatal(err)
	}
	if refs := p.SecretRefs(); len(refs) != 1 || refs[0] != "GITHUB_TOKEN" {
		t.Fatalf("%v", refs)
	}
	bad := map[string]string{
		"host not allowlisted": "    - {host: other.com, header: Authorization, value: \"{{secret:A}}\"}\n",
		"wildcard host":        "    - {host: \"*.example.com\", header: Authorization, value: \"{{secret:A}}\"}\n",
		"no secret reference":  "    - {host: api.github.com, header: Authorization, value: \"Bearer hardcoded\"}\n",
		"malformed reference":  "    - {host: api.github.com, header: Authorization, value: \"{{ secret:A }}\"}\n",
		"lowercase name":       "    - {host: api.github.com, header: Authorization, value: \"{{secret:a}}\"}\n",
		"host header":          "    - {host: api.github.com, header: Host, value: \"{{secret:A}}\"}\n",
		"content-length":       "    - {host: api.github.com, header: Content-Length, value: \"{{secret:A}}\"}\n",
		"header with newline":  "    - {host: api.github.com, header: \"X-A\\nB\", value: \"{{secret:A}}\"}\n",
		"header with colon":    "    - {host: api.github.com, header: \"X:A\", value: \"{{secret:A}}\"}\n",
		"empty header":         "    - {host: api.github.com, header: \"\", value: \"{{secret:A}}\"}\n",
	}
	for name, rule := range bad {
		if _, err := Parse([]byte(base + rule)); err == nil {
			t.Errorf("%s: expected a validation error", name)
		}
	}
}

func TestWarnsWhenOpenExecMakesBrowserLimitsMoot(t *testing.T) {
	mk := func(doc string) Policy {
		p, err := Parse([]byte(doc))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// open exec plus a browser approval rule: warn
	if w := mk("actions: [exec, browser_navigate, browser_type]\napproval_required: [\"browser_type\"]\n").Warnings(); len(w) != 1 {
		t.Fatalf("want one warning, got %v", w)
	}
	// browser tools left out of actions with open exec: warn
	if w := mk("actions: [exec, screenshot]\n").Warnings(); len(w) != 1 {
		t.Fatalf("want one warning, got %v", w)
	}
	// exec restricted by an allowlist: no warning
	if w := mk("actions: [exec, browser_type]\nexec:\n  allow: [\"ls *\"]\napproval_required: [\"browser_type\"]\n").Warnings(); len(w) != 0 {
		t.Fatalf("unexpected warning: %v", w)
	}
	// no exec at all: no warning
	if w := mk("actions: [browser_navigate, browser_type]\napproval_required: [\"browser_type\"]\n").Warnings(); len(w) != 0 {
		t.Fatalf("unexpected warning: %v", w)
	}
	// open exec but the policy makes no browser promises: no warning
	if w := mk("actions: [exec, browser_navigate, browser_text, browser_click, browser_type]\n").Warnings(); len(w) != 0 {
		t.Fatalf("unexpected warning: %v", w)
	}
}

func TestNetworkModeAndPresets(t *testing.T) {
	if _, err := Parse([]byte("actions: [exec]\nnetwork:\n  mode: open\n")); err != nil {
		t.Fatalf("open mode must be accepted: %v", err)
	}
	if _, err := Parse([]byte("actions: [exec]\nnetwork:\n  mode: wide\n")); err == nil {
		t.Fatal("unknown mode must be refused")
	}
	if _, err := Parse([]byte("actions: [exec]\nnetwork:\n  allow: [\"*\"]\n")); err == nil || !strings.Contains(err.Error(), "network.mode: open") {
		t.Fatalf("a bare * must be refused with a pointer to mode: open, got %v", err)
	}
	p := Default()
	if err := p.ApplyPreset("web-dev"); err != nil {
		t.Fatal(err)
	}
	if p.Network.Mode != "" || len(p.Network.Allow) == 0 {
		t.Fatalf("web-dev should be an allowlist: %+v", p.Network)
	}
	if err := p.ApplyPreset("open"); err != nil || p.Network.Mode != NetworkOpen || len(p.Network.Allow) != 0 {
		t.Fatalf("open: %v %+v", err, p.Network)
	}
	if err := p.ApplyPreset("none"); err != nil || p.Network.Mode != "" || len(p.Network.Allow) != 0 {
		t.Fatalf("none: %v %+v", err, p.Network)
	}
	if err := p.ApplyPreset("everything"); err == nil {
		t.Fatal("unknown preset must be refused")
	}
	// every preset must produce a valid policy
	for _, name := range PresetNames() {
		q := Default()
		if err := q.ApplyPreset(name); err != nil {
			t.Fatal(err)
		}
		if err := q.Validate(); err != nil {
			t.Errorf("preset %s gives an invalid policy: %v", name, err)
		}
	}
}

// Applying a preset must keep the hosts credential injection depends on.
func TestApplyPresetKeepsInjectionHostsInAllowlist(t *testing.T) {
	p := Default()
	p.Network.Allow = []string{"api.example.com"}
	p.Network.Inject = []InjectRule{{Host: "api.example.com", Header: "Authorization", Value: "Bearer {{secret:TOKEN}}"}}
	if err := p.ApplyPreset("none"); err != nil {
		t.Fatal(err)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("policy invalid after preset: %v", err)
	}
	found := false
	for _, h := range p.Network.Allow {
		if h == "api.example.com" {
			found = true
		}
	}
	if !found {
		t.Fatal("injection host dropped from the allowlist")
	}
}
