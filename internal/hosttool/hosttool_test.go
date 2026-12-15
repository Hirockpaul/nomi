package hosttool

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestFindFallsBackToSbinDirs(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // the tool is not on PATH
	sbin := t.TempDir()
	tool := filepath.Join(sbin, "mke2fs-test")
	if err := os.WriteFile(tool, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := find("mke2fs-test", []string{t.TempDir(), sbin})
	if err != nil || got != tool {
		t.Fatalf("got %q, %v; want %q", got, err, tool)
	}
}

func TestFindPrefersPATH(t *testing.T) {
	bin, sbin := t.TempDir(), t.TempDir()
	for _, d := range []string{bin, sbin} {
		if err := os.WriteFile(filepath.Join(d, "tool-x"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	got, err := find("tool-x", []string{sbin})
	if err != nil || got != filepath.Join(bin, "tool-x") {
		t.Fatalf("got %q, %v", got, err)
	}
}

func TestFindMissingAndNotExecutable(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "plain"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"absent-tool", "plain"} {
		if _, err := find(name, []string{d}); !errors.Is(err, exec.ErrNotFound) {
			t.Fatalf("%s: want ErrNotFound, got %v", name, err)
		}
	}
}
