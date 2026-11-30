// Package egress implements Nomi's outbound network control: the rules file
// shared between the daemon and the proxy, and the proxy itself.
package egress

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

// BasePort is the first per-agent proxy port.
const BasePort = 3200

// AgentRules is one agent's egress configuration.
type AgentRules struct {
	// Port is the proxy port dedicated to this agent. The proxy identifies the
	// agent by the port it connected to (Chromium cannot send proxy credentials).
	Port int `json:"port"`
	// Subnet is the CIDR of the agent's private network. The proxy listens for
	// this agent only on its own interface inside that subnet, so one agent
	// cannot reach another agent's proxy port (or use its allowlist).
	Subnet string `json:"subnet,omitempty"`
	// Allow lists destination hosts: "example.com" (just that host) or
	// "*.example.com" (that host and every subdomain).
	Allow []string `json:"allow"`
	// Open lets the agent reach any host (still only through this proxy, still
	// never the private, loopback, link-local or metadata ranges). Set only by
	// an explicit policy choice; every request stays in the audit log.
	Open bool `json:"open,omitempty"`
	// Ports lists allowed destination ports (default 80, 443).
	Ports []int `json:"ports,omitempty"`
	// Inject lists credential-injection rules. Values are templates such as
	// "Bearer {{secret:NAME}}"; the proxy expands them from the secret store at
	// request time. The rules file itself never contains secret values.
	Inject []InjectRule `json:"inject,omitempty"`
}

// InjectRule adds one header to HTTPS requests the agent makes to Host.
type InjectRule struct {
	Host   string `json:"host"`
	Header string `json:"header"`
	Value  string `json:"value"`
}

// Rules is the whole rules file.
type Rules struct {
	Agents map[string]AgentRules `json:"agents"`
}

// Store is the daemon's handle on the rules file.
type Store struct {
	mu   sync.Mutex
	path string
	// AckPath is the file the proxy writes the hash of the rules it has applied
	// to. When set, Set waits (briefly) until the new rules are live.
	AckPath string
	last    string // hash of the file as last saved
}

// applyWait bounds how long Set waits for the proxy to pick up new rules.
const applyWait = 3 * time.Second

// NewStore returns a Store for the rules file at path.
func NewStore(path string) *Store { return &Store{path: path} }

func (s *Store) load() (Rules, error) {
	r := Rules{Agents: map[string]AgentRules{}}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return r, nil
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, fmt.Errorf("parse %s: %w", s.path, err)
	}
	if r.Agents == nil {
		r.Agents = map[string]AgentRules{}
	}
	return r, nil
}

func (s *Store) save(r Rules) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	s.last = hex.EncodeToString(sum[:])
	return os.Rename(tmp, s.path)
}

// waitApplied blocks until the proxy reports it applied the rules with this
// hash. It returns quietly if there is no proxy to ask (no ack file yet) or it
// does not answer in time: the rules are saved either way and the proxy picks
// them up within a fraction of a second.
func (s *Store) waitApplied(stamp string) {
	if s.AckPath == "" || stamp == "" {
		return
	}
	if _, err := os.Stat(s.AckPath); err != nil {
		return // the proxy has never run
	}
	deadline := time.Now().Add(applyWait)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(s.AckPath); err == nil && strings.TrimSpace(string(b)) == stamp {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// Ensure returns the agent's rules, allocating a proxy port on first use. With
// no entry the proxy denies everything for that agent.
func (s *Store) Ensure(agent string) (AgentRules, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return AgentRules{}, err
	}
	if a, ok := r.Agents[agent]; ok {
		return a, nil
	}
	used := map[int]bool{}
	for _, a := range r.Agents {
		used[a.Port] = true
	}
	port := BasePort
	for used[port] {
		port++
	}
	a := AgentRules{Port: port, Allow: []string{}}
	r.Agents[agent] = a
	return a, s.save(r)
}

// SetSubnet records the agent's network CIDR.
func (s *Store) SetSubnet(agent, subnet string) error {
	if _, err := s.Ensure(agent); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return err
	}
	a := r.Agents[agent]
	if a.Subnet == subnet {
		return nil
	}
	a.Subnet = subnet
	r.Agents[agent] = a
	return s.save(r)
}

// Set replaces an agent's allowlist, keeping its port.
func (s *Store) Set(agent string, allow []string, ports []int, inject []InjectRule) error {
	return s.SetRules(agent, AgentRules{Allow: allow, Ports: ports, Inject: inject})
}

// SetRules replaces an agent's allowlist, ports, injection rules and open flag,
// keeping its proxy port and subnet.
func (s *Store) SetRules(agent string, r AgentRules) error {
	if _, err := s.Ensure(agent); err != nil {
		return err
	}
	stamp, err := s.set(agent, r)
	if err != nil {
		return err
	}
	s.waitApplied(stamp) // return only once the new rules are live
	return nil
}

func (s *Store) set(agent string, in AgentRules) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return "", err
	}
	a := r.Agents[agent]
	a.Allow = append([]string{}, in.Allow...)
	a.Ports = append([]int(nil), in.Ports...)
	a.Inject = append([]InjectRule(nil), in.Inject...)
	a.Open = in.Open
	r.Agents[agent] = a
	if err := s.save(r); err != nil {
		return "", err
	}
	return s.last, nil
}

// Remove forgets an agent (its port is freed and the proxy stops listening).
func (s *Store) Remove(agent string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return err
	}
	if _, ok := r.Agents[agent]; !ok {
		return nil
	}
	delete(r.Agents, agent)
	return s.save(r)
}

// Agents lists agents in the rules file.
func (s *Store) Agents() ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.load()
	if err != nil {
		return nil, err
	}
	var out []string
	for n := range r.Agents {
		out = append(out, n)
	}
	sort.Strings(out)
	return out, nil
}
