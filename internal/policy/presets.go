package policy

import (
	"fmt"
	"strings"
)

// Network modes. The empty mode is the allowlist.
const (
	NetworkAllowlist = "allowlist"
	NetworkOpen      = "open"
)

// Preset is a named starting point for a computer's network access.
type Preset struct {
	Name        string
	Description string
	Mode        string   // "" or NetworkOpen
	Allow       []string // allowlist hosts ("*.x.com" covers x.com and its subdomains)
}

// Presets returns the built-in network presets in display order.
func Presets() []Preset {
	return []Preset{
		{Name: "none", Description: "No network at all (the default and the safest)."},
		{
			Name:        "web-dev",
			Description: "Package registries and code hosting: GitHub, PyPI, npm, Go, crates.io, Debian.",
			Allow: []string{
				"github.com", "*.github.com", "*.githubusercontent.com",
				"pypi.org", "files.pythonhosted.org",
				"registry.npmjs.org", "*.npmjs.org",
				"proxy.golang.org", "sum.golang.org",
				"crates.io", "static.crates.io", "index.crates.io",
				"deb.debian.org", "security.debian.org",
			},
		},
		{
			Name:        "open",
			Description: "Any website, on ports 80/443, through the proxy. The private, loopback, link-local and cloud-metadata ranges stay blocked and every request is audited. Use only for agents you trust with the open internet.",
			Mode:        NetworkOpen,
		},
	}
}

// PresetNames lists the preset names.
func PresetNames() []string {
	var n []string
	for _, p := range Presets() {
		n = append(n, p.Name)
	}
	return n
}

// ValidPreset reports whether name is a built-in preset.
func ValidPreset(name string) bool {
	for _, p := range Presets() {
		if p.Name == name {
			return true
		}
	}
	return false
}

// ApplyPreset replaces the policy's network access with a preset. Injection
// rules are kept (their hosts stay in the allowlist, which they require), and
// so are custom ports.
func (p *Policy) ApplyPreset(name string) error {
	var pre *Preset
	for _, c := range Presets() {
		if c.Name == name {
			c := c
			pre = &c
		}
	}
	if pre == nil {
		return fmt.Errorf("unknown network preset %q (choose from: %s)", name, strings.Join(PresetNames(), ", "))
	}
	p.Network.Mode = pre.Mode
	p.Network.Allow = append([]string(nil), pre.Allow...)
	for _, r := range p.Network.Inject {
		found := false
		for _, h := range p.Network.Allow {
			if h == r.Host {
				found = true
			}
		}
		if !found {
			p.Network.Allow = append(p.Network.Allow, r.Host)
		}
	}
	return nil
}
