package agent

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Hirockpaul/nomi/internal/egress"
	"github.com/Hirockpaul/nomi/internal/policy"
	"github.com/Hirockpaul/nomi/internal/runtime"
)

type netRT struct{ runtime.Runtime }

func (netRT) ImageExists(context.Context, string) (bool, error) { return true, nil }
func (netRT) Capabilities() runtime.Capabilities                { return runtime.Capabilities{HostVolumes: true} }
func (netRT) Create(_ context.Context, s runtime.Spec) (runtime.Computer, error) {
	return runtime.Computer{Name: s.Name, State: runtime.StateCreated}, nil
}
func (netRT) Inspect(_ context.Context, n string) (runtime.Computer, error) {
	return runtime.Computer{Name: n, State: runtime.StateStopped}, nil
}

func netManager(t *testing.T) (*Manager, *egress.Store) {
	dir := t.TempDir()
	m := NewManager(netRT{}, "fake", dir, "img")
	m.SetPolicies(policy.Store{Dir: filepath.Join(dir, "policies")})
	st := egress.NewStore(filepath.Join(dir, "rules.json"))
	m.EnableEgress(st, egress.CAStore{Dir: filepath.Join(dir, "ca")}, runtime.EgressSpec{})
	return m, st
}

func TestNewComputersHaveNoNetworkByDefault(t *testing.T) {
	m, _ := netManager(t)
	m.egress = nil // no proxy in this test
	if _, err := m.Create(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if m.policies.Exists("a") {
		t.Fatal("no preset: no policy file should be written (the built-in default has no network)")
	}
}

func TestCreateWithPresetWritesPolicyAndRules(t *testing.T) {
	// prepareNetwork needs a real proxy and Docker network; assert the policy side here
	m, _ := netManager(t)
	m.egress = nil // no proxy in this test; the policy file is what we check
	if _, err := m.CreateWithNetwork(context.Background(), "a", "web-dev"); err != nil {
		t.Fatal(err)
	}
	pol, err := m.policies.Load("a")
	if err != nil {
		t.Fatal(err)
	}
	if len(pol.Network.Allow) == 0 || pol.Network.Mode != "" {
		t.Fatalf("web-dev should give an allowlist: %+v", pol.Network)
	}
	if _, err := m.CreateWithNetwork(context.Background(), "b", "open"); err != nil {
		t.Fatal(err)
	}
	if pb, _ := m.policies.Load("b"); pb.Network.Mode != policy.NetworkOpen {
		t.Fatalf("open: %+v", pb.Network)
	}
	if _, err := m.CreateWithNetwork(context.Background(), "c", "everything"); err == nil {
		t.Fatal("an unknown preset must be refused")
	}
}

// default_network applies to computers without a policy, and never rewrites an existing policy.
func TestDefaultNetworkOnlyAppliesWhenThereIsNoPolicy(t *testing.T) {
	m, _ := netManager(t)
	m.egress = nil
	m.SetDefaultNetwork("web-dev")
	if _, err := m.Create(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if pa, _ := m.policies.Load("a"); len(pa.Network.Allow) == 0 {
		t.Fatal("default_network web-dev should have been applied")
	}
	// the user's own policy for "b" must survive a recreate
	if _, err := m.policies.Set("b", []byte("actions: [exec]\nnetwork:\n  allow: [only.example.com]\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Create(context.Background(), "b"); err != nil {
		t.Fatal(err)
	}
	pb, _ := m.policies.Load("b")
	if len(pb.Network.Allow) != 1 || pb.Network.Allow[0] != "only.example.com" {
		t.Fatalf("an existing policy was overwritten by default_network: %+v", pb.Network)
	}
}

func TestSetNetworkPresetUpdatesProxyRules(t *testing.T) {
	m, st := netManager(t)
	ctx := context.Background()
	if _, err := st.Ensure("a"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetNetworkPreset(ctx, "a", "open"); err != nil {
		t.Fatal(err)
	}
	if r, _ := st.Ensure("a"); !r.Open {
		t.Fatalf("open preset must set the proxy's open flag: %+v", r)
	}
	if _, err := m.SetNetworkPreset(ctx, "a", "web-dev"); err != nil {
		t.Fatal(err)
	}
	if r, _ := st.Ensure("a"); r.Open || len(r.Allow) == 0 {
		t.Fatalf("web-dev must turn open off and set an allowlist: %+v", r)
	}
	if _, err := m.SetNetworkPreset(ctx, "a", "none"); err != nil {
		t.Fatal(err)
	}
	if r, _ := st.Ensure("a"); r.Open || len(r.Allow) != 0 {
		t.Fatalf("none must close everything: %+v", r)
	}
}
