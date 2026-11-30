package secrets

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecoverForeignOwned(t *testing.T) {
	const me = 1000
	setup := func(t *testing.T) (parent, stage string) {
		root := t.TempDir()
		parent = filepath.Join(root, "nomi-1000-x")
		stage = filepath.Join(parent, "secrets")
		if err := os.MkdirAll(stage, 0o700); err != nil {
			t.Fatal(err)
		}
		return
	}
	cases := []struct {
		name    string
		foreign func(parent, stage string) string // path owned by someone else ("" = none)
		moved   bool
	}{
		{"all ours", func(_, _ string) string { return "" }, false},
		{"stage is root-owned", func(_, s string) string { return s }, true},
		{"parent is root-owned", func(p, _ string) string { return p }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			parent, stage := setup(t)
			bad := c.foreign(parent, stage)
			owner := func(p string) (int, error) {
				if p == bad {
					return 0, nil
				}
				return me, nil
			}
			if err := recoverForeignOwned(stage, me, owner); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(bad)
			if c.moved {
				if !os.IsNotExist(err) {
					t.Fatalf("%s should have been moved aside (err=%v)", bad, err)
				}
				m, _ := filepath.Glob(bad + ".foreign-*")
				if len(m) != 1 {
					t.Fatalf("expected one moved-aside dir, got %v", m)
				}
			} else if err != nil && bad != "" {
				t.Fatal(err)
			}
			// after recovery the normal path can be created
			if err := os.MkdirAll(stage, 0o700); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("missing path is fine", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "a", "b")
		if err := recoverForeignOwned(missing, me, fileOwner); err != nil {
			t.Fatal(err)
		}
	})
}
