package api

import "testing"

// File paths are canonicalised before policy rules run, so no spelling of a
// protected path dodges an approval rule.
func TestPolicyPathHasOneSpellingPerFile(t *testing.T) {
	for _, in := range []string{
		".ssh/key", "./.ssh/key", "a/../.ssh/key", ".ssh//key", ".ssh/./key", "//home/agent/workspace/.ssh/key",
		"/home/agent/workspace/.ssh/key", "/home/agent/workspace/x/../.ssh/key", `.ssh\key`,
	} {
		if got := policyPath(in); got != ".ssh/key" {
			t.Errorf("policyPath(%q) = %q", in, got)
		}
	}
	for in, want := range map[string]string{"/home/agent/workspace": ".", "/etc/passwd": "/etc/passwd", "../x": "../x", "": "."} {
		if got := policyPath(in); got != want {
			t.Errorf("policyPath(%q) = %q want %q", in, got, want)
		}
	}
}
