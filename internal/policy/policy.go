// Package policy decides what an agent may do. Policies are declarative YAML,
// default-deny for actions, and are enforced by the daemon, outside the model
// and outside the guest.
package policy

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/Hirockpaul/nomi/internal/secrets"
)

// Verdict is the outcome of evaluating an action.
type Verdict string

const (
	Allow   Verdict = "allow"
	Deny    Verdict = "deny"
	Approve Verdict = "approve" // needs a human decision
)

// Decision explains a verdict.
type Decision struct {
	Verdict Verdict
	Reason  string
}

// Policy is one agent's policy.
type Policy struct {
	// Actions lists permitted action names (globs). Anything else is denied.
	Actions []string `yaml:"actions"`
	Exec    struct {
		// Allow, if non-empty, restricts exec command lines to these globs. A
		// glob never admits a line with shell control characters (; & | ` $ ( ) < >
		// or a newline): write such a command out in full to allow it.
		Allow []string `yaml:"allow,omitempty"`
		// Deny blocks matching command lines. Best effort: command text can be
		// obfuscated, so rely on approvals and isolation, not on this alone.
		Deny []string `yaml:"deny,omitempty"`
	} `yaml:"exec"`
	Network struct {
		// Mode is "allowlist" (default: only the hosts in Allow) or "open" (any
		// host on the allowed ports, still only through the egress proxy; the
		// private, loopback, link-local and metadata ranges stay blocked). It is
		// a deliberate choice: "*" in Allow is refused.
		Mode string `yaml:"mode,omitempty"`
		// Allow lists destination host globs reachable through the egress proxy:
		// "example.com" (that host only) or "*.example.com" (that host and every
		// subdomain). Empty (with mode allowlist) means no network access.
		Allow []string `yaml:"allow,omitempty"`
		// Ports lists allowed destination ports (default 80 and 443).
		Ports []int `yaml:"ports,omitempty"`
		// Inject adds a header, with secret values filled in, to HTTPS requests
		// to a host. The agent never sees the value: the egress proxy decrypts
		// the connection to that host and adds the header.
		Inject []InjectRule `yaml:"inject,omitempty"`
	} `yaml:"network"`
	// ApprovalRequired lists "action" or "action:pattern" rules that need a
	// human approval before running.
	ApprovalRequired []string `yaml:"approval_required,omitempty"`
}

// InjectRule adds one header to HTTPS requests to one host.
type InjectRule struct {
	// Host must be listed (exactly) in network.allow. No wildcards.
	Host string `yaml:"host" json:"host"`
	// Header is the header name to set (it replaces any value the agent sent).
	Header string `yaml:"header" json:"header"`
	// Value may reference secrets as {{secret:NAME}}, e.g. "Bearer {{secret:GITHUB_TOKEN}}".
	Value string `yaml:"value" json:"value"`
}

var headerNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)

// Headers that must never be injected: they would break framing or routing.
var forbiddenHeaders = map[string]bool{
	"host": true, "content-length": true, "transfer-encoding": true, "connection": true,
	"upgrade": true, "te": true, "trailer": true, "keep-alive": true, "proxy-authorization": true,
	"proxy-connection": true, "content-encoding": true,
}

// SecretRefs returns every secret name the policy's inject rules use.
func (p Policy) SecretRefs() []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range p.Network.Inject {
		for _, n := range secrets.References(r.Value) {
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	return out
}

// AllActions are every action the daemon can authorize.
var AllActions = []string{
	"exec", "read_file", "write_file", "list_files", "screenshot",
	"browser_navigate", "browser_text", "browser_click", "browser_type",
	"checkpoint", "list_checkpoints", "rollback",
}

// Default is used when an agent has no policy file: everything except
// rollback needs no approval, sudo is denied, destructive shell commands and
// rollback need approval, and there is no network access.
func Default() Policy {
	var p Policy
	p.Actions = append([]string(nil), AllActions...)
	p.Exec.Deny = []string{"*sudo *"}
	p.ApprovalRequired = []string{"rollback", "exec:*rm -r*", "exec:*rm -fr*", "exec:*mkfs*", "exec:*dd if=*"}
	return p
}

var hostRe = regexp.MustCompile(`^(\*\.)?[a-z0-9]([a-z0-9.-]*[a-z0-9])?$`)

// Validate checks the policy for mistakes.
func (p Policy) Validate() error {
	if len(p.Actions) == 0 {
		return errors.New("policy: actions must list at least one action (default-deny)")
	}
	known := map[string]bool{}
	for _, a := range AllActions {
		known[a] = true
	}
	for _, pat := range p.Actions {
		if pat == "" {
			return errors.New("policy: empty action pattern")
		}
		matched := false
		for a := range known {
			if Match(pat, a) {
				matched = true
			}
		}
		if !matched {
			return fmt.Errorf("policy: action pattern %q matches no known action (%s)", pat, strings.Join(AllActions, ", "))
		}
	}
	for _, list := range [][]string{p.Exec.Allow, p.Exec.Deny} {
		for _, pat := range list {
			if pat == "" {
				return errors.New("policy: empty exec pattern")
			}
		}
	}
	switch p.Network.Mode {
	case "", NetworkAllowlist, NetworkOpen:
	default:
		return fmt.Errorf("policy: network.mode must be allowlist or open, got %q", p.Network.Mode)
	}
	for _, h := range p.Network.Allow {
		if h == "*" {
			return errors.New(`policy: network.allow "*" is not accepted; to allow the open internet say so explicitly with network.mode: open (private and metadata addresses stay blocked)`)
		}
		if !hostRe.MatchString(h) {
			return fmt.Errorf("policy: network.allow %q must be a host like example.com or *.example.com", h)
		}
	}
	for i, r := range p.Network.Inject {
		where := fmt.Sprintf("policy: network.inject[%d]", i)
		allowed := false
		for _, h := range p.Network.Allow {
			if h == r.Host {
				allowed = true
			}
		}
		if r.Host == "" || strings.Contains(r.Host, "*") {
			return fmt.Errorf("%s: host must be one exact host name (no wildcards)", where)
		}
		if !allowed {
			return fmt.Errorf("%s: host %q must also be listed in network.allow", where, r.Host)
		}
		if !headerNameRe.MatchString(r.Header) || forbiddenHeaders[strings.ToLower(r.Header)] {
			return fmt.Errorf("%s: header %q is not allowed", where, r.Header)
		}
		if len(secrets.References(r.Value)) == 0 {
			return fmt.Errorf("%s: value must reference at least one secret as {{secret:NAME}}; put non-secret headers in your own requests", where)
		}
		if secrets.HasMalformedRef(r.Value) {
			return fmt.Errorf("%s: value contains a malformed {{...}} reference (use exactly {{secret:NAME}} with an UPPER_CASE name)", where)
		}
		if len(r.Value) > 2048 {
			return fmt.Errorf("%s: value is too long", where)
		}
	}
	for _, port := range p.Network.Ports {
		if port < 1 || port > 65535 {
			return fmt.Errorf("policy: invalid port %d", port)
		}
	}
	for _, r := range p.ApprovalRequired {
		act, _, _ := strings.Cut(r, ":")
		if act == "" {
			return fmt.Errorf("policy: bad approval_required rule %q", r)
		}
	}
	return nil
}

// Match reports whether s matches the glob pattern, where * matches any
// sequence of characters (including spaces and slashes). Anchored, case-sensitive.
func Match(pattern, s string) bool {
	parts := strings.Split(pattern, "*")
	if len(parts) == 1 {
		return pattern == s
	}
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for _, mid := range parts[1 : len(parts)-1] {
		i := strings.Index(s, mid)
		if i < 0 {
			return false
		}
		s = s[i+len(mid):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
}

// shellControl are characters that let a shell command line run something
// other than what a glob like "git *" appears to allow ("git status; curl x|sh").
const shellControl = ";&|`$()<>\n\r"

// allowedExec reports whether an exec.allow rule admits the command line. A
// wildcard rule never admits a line containing shell control characters, since
// "*" would otherwise swallow a second command; such a line must be listed
// exactly (no wildcard) to run. Fail-closed: a rare false deny is acceptable.
func allowedExec(allow []string, line string) bool {
	unsafe := strings.ContainsAny(line, shellControl)
	for _, pat := range allow {
		if strings.Contains(pat, "*") {
			if !unsafe && Match(pat, line) {
				return true
			}
		} else if pat == line {
			return true
		}
	}
	return false
}

func matchAny(patterns []string, s string) (string, bool) {
	for _, p := range patterns {
		if Match(p, s) {
			return p, true
		}
	}
	return "", false
}

// Evaluate decides an action. arg is the action's main argument (the command
// line for exec, a path for file actions, a URL or selector for the browser).
func (p Policy) Evaluate(action, arg string) Decision {
	if _, ok := matchAny(p.Actions, action); !ok {
		return Decision{Deny, fmt.Sprintf("action %q is not permitted by policy", action)}
	}
	if action == "exec" {
		if pat, ok := matchAny(p.Exec.Deny, arg); ok {
			return Decision{Deny, fmt.Sprintf("command matches exec.deny rule %q", pat)}
		}
		if len(p.Exec.Allow) > 0 {
			if !allowedExec(p.Exec.Allow, arg) {
				return Decision{Deny, "command is not in the exec.allow list"}
			}
		}
	}
	for _, rule := range p.ApprovalRequired {
		act, pat, hasPat := strings.Cut(rule, ":")
		if !Match(act, action) {
			continue
		}
		if !hasPat || Match(pat, arg) {
			return Decision{Approve, fmt.Sprintf("requires approval (rule %q)", rule)}
		}
	}
	return Decision{Allow, ""}
}

// Parse decodes and validates a policy document (strict: unknown keys fail).
func Parse(b []byte) (Policy, error) {
	var p Policy
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		if errors.Is(err, io.EOF) {
			return p, errors.New("policy is empty")
		}
		return p, fmt.Errorf("parse policy: %w", err)
	}
	return p, p.Validate()
}

// Marshal renders a policy as YAML.
func Marshal(p Policy) ([]byte, error) { return yaml.Marshal(p) }

// Store keeps per-agent policy files in a directory.
type Store struct{ Dir string }

func (s Store) path(agent string) string { return filepath.Join(s.Dir, agent+".yaml") }

// Exists reports whether the agent has its own policy file.
func (s Store) Exists(agent string) bool {
	_, err := os.Stat(s.path(agent))
	return err == nil
}

// Load returns the agent's policy, or Default if it has none. A policy file
// that exists but is invalid is an error (never silently replaced by a
// weaker default).
func (s Store) Load(agent string) (Policy, error) {
	b, err := os.ReadFile(s.path(agent))
	if errors.Is(err, os.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return Policy{}, err
	}
	return Parse(b)
}

// Set validates and stores the policy document for an agent.
func (s Store) Set(agent string, doc []byte) (Policy, error) {
	p, err := Parse(doc)
	if err != nil {
		return p, err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return p, err
	}
	tmp := s.path(agent) + ".tmp"
	if err := os.WriteFile(tmp, doc, 0o600); err != nil {
		return p, err
	}
	return p, os.Rename(tmp, s.path(agent))
}

// Remove deletes an agent's policy file.
func (s Store) Remove(agent string) error {
	err := os.Remove(s.path(agent))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Agents lists agents that have a policy file.
func (s Store) Agents() []string {
	des, err := os.ReadDir(s.Dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, de := range des {
		if n, ok := strings.CutSuffix(de.Name(), ".yaml"); ok && !de.IsDir() {
			out = append(out, n)
		}
	}
	return out
}

// Warnings lists things a valid policy does that its author probably does not
// expect. They never block a policy; `nomi policy set` prints them.
func (p Policy) Warnings() []string {
	var w []string
	execOpen := false
	if _, ok := matchAny(p.Actions, "exec"); ok && len(p.Exec.Allow) == 0 {
		execOpen = true
	}
	browserRules := false
	for _, a := range []string{"browser_navigate", "browser_text", "browser_click", "browser_type"} {
		if _, ok := matchAny(p.Actions, a); !ok {
			browserRules = true
		}
	}
	for _, r := range p.ApprovalRequired {
		if act, _, _ := strings.Cut(r, ":"); strings.HasPrefix(act, "browser_") {
			browserRules = true
		}
	}
	if execOpen && browserRules {
		w = append(w, "exec is allowed without an exec.allow list, so the agent can drive the browser itself "+
			"(on Docker computers and on older Firecracker guest images the browser's profile files and display are reachable from a shell; "+
			"Firecracker computers on a current guest image run the browser as a separate user). "+
			"Your browser_* limits and approvals only cover the structured browser tools. To enforce them, "+
			"restrict exec with exec.allow or leave exec out of actions. See docs/THREAT_MODEL.md.")
	}
	return w
}
