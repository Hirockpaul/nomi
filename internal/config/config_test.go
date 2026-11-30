package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDefaultsWhenMissing(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Socket != filepath.Join(dir, "nomid.sock") || cfg.LogLevel != "info" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
}

func TestLoadOverridesAndEmptyFile(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(Path(dir), []byte("log_level: debug\n"), 0o600)
	cfg, err := Load(dir)
	if err != nil || cfg.LogLevel != "debug" {
		t.Fatalf("got %+v, %v", cfg, err)
	}
	os.WriteFile(Path(dir), nil, 0o600)
	if _, err := Load(dir); err != nil {
		t.Fatalf("empty file should use defaults: %v", err)
	}
}

func TestLoadErrors(t *testing.T) {
	cases := map[string]string{
		"unknown field": "bogus: 1\n",
		"bad level":     "log_level: loud\n",
		"bad yaml":      "log_level: [\n",
		"long socket":   "socket: /" + strings.Repeat("a", 120) + "\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			os.WriteFile(Path(dir), []byte(body), 0o600)
			if _, err := Load(dir); err == nil {
				t.Fatal("expected error")
			}
		})
	}
}

func TestValidateRelativeDataDir(t *testing.T) {
	c := Default("relative")
	if err := c.Validate(); err == nil {
		t.Fatal("expected error for relative data_dir")
	}
}

func TestInitIdempotentAndPrivate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nomi")
	created, err := Init(dir)
	if err != nil || !created {
		t.Fatalf("first init: %v %v", created, err)
	}
	created, err = Init(dir)
	if err != nil || created {
		t.Fatalf("second init: %v %v", created, err)
	}
	fi, _ := os.Stat(dir)
	if fi.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode %v", fi.Mode().Perm())
	}
}

func TestDefaultNetworkAndCheckpointBrowserValidation(t *testing.T) {
	c := Default(t.TempDir())
	if c.DefaultNetwork != "none" || c.CheckpointBrowser != "no_logins" {
		t.Fatalf("safe defaults expected: %+v", c)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"web-dev", "open", "none"} {
		c.DefaultNetwork = v
		if err := c.Validate(); err != nil {
			t.Errorf("default_network %q: %v", v, err)
		}
	}
	c.DefaultNetwork = "wide-open"
	if err := c.Validate(); err == nil {
		t.Error("unknown default_network must be refused")
	}
	c = Default(t.TempDir())
	c.CheckpointBrowser = "everything"
	if err := c.Validate(); err == nil {
		t.Error("unknown checkpoint_browser must be refused")
	}
}
