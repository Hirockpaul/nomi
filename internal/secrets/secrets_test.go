package secrets

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSetGetListDelete(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "secrets")}
	if err := s.Set("GITHUB_TOKEN", []byte("ghp_abc123")); err != nil {
		t.Fatal(err)
	}
	if v, err := s.Get("GITHUB_TOKEN"); err != nil || string(v) != "ghp_abc123" {
		t.Fatalf("%q %v", v, err)
	}
	s.Set("GITHUB_TOKEN", []byte("rotated"))
	if v, _ := s.Get("GITHUB_TOKEN"); string(v) != "rotated" {
		t.Fatal("rotation not applied")
	}
	s.Set("A_KEY", []byte("x"))
	metas, _ := s.List()
	if len(metas) != 2 || metas[0].Name != "A_KEY" || metas[1].Bytes != len("rotated") {
		t.Fatalf("%+v", metas)
	}
	fi, _ := os.Stat(filepath.Join(s.Dir, "GITHUB_TOKEN"))
	di, _ := os.Stat(s.Dir)
	if fi.Mode().Perm() != 0o600 || di.Mode().Perm() != 0o700 {
		t.Fatalf("modes: file %v dir %v", fi.Mode().Perm(), di.Mode().Perm())
	}
	if err := s.Delete("A_KEY"); err != nil || s.Exists("A_KEY") {
		t.Fatal("delete failed")
	}
	if err := s.Delete("A_KEY"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	if _, err := s.Get("NOPE"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestNamesAndValuesAreValidated(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	for _, bad := range []string{"", "lower", "1ABC", "A-B", "../X", "A B", strings.Repeat("A", 65), "A/B"} {
		if err := s.Set(bad, []byte("v")); !errors.Is(err, ErrInvalid) {
			t.Errorf("name %q should be invalid, got %v", bad, err)
		}
	}
	for name, v := range map[string]string{
		"empty": "", "newline": "abc\ndef", "crlf header injection": "tok\r\nX-Evil: 1",
		"nul": "a\x00b", "tab": "a\tb", "non-ascii": "tökén", "too long": strings.Repeat("a", MaxValue+1),
	} {
		if err := s.Set("OK", []byte(v)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: should be refused, got %v", name, err)
		}
	}
	if err := s.Set("OK", []byte("Bearer abc.def-123_~+/=")); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(s.Dir); len(entries) != 1 {
		t.Fatalf("refused secrets must leave no files: %v", entries)
	}
}

func TestTemplates(t *testing.T) {
	if got := References("Bearer {{secret:A}} and {{secret:B_2}} and {{secret:A}}"); strings.Join(got, ",") != "A,B_2" {
		t.Fatalf("%v", got)
	}
	for _, bad := range []string{"{{secret:lower}}", "{{ secret:A }}", "{{secret:}}", "x{{y", "{{secret:A}"} {
		if !HasMalformedRef(bad) {
			t.Errorf("%q should be flagged as malformed", bad)
		}
	}
	if HasMalformedRef("Bearer {{secret:A}}") || HasMalformedRef("plain") {
		t.Error("valid templates must not be flagged")
	}
	vals := map[string]string{"A": "aaa", "B": "bbb"}
	get := func(n string) ([]byte, error) {
		if v, ok := vals[n]; ok {
			return []byte(v), nil
		}
		return nil, ErrNotFound
	}
	out, used, err := Expand("Bearer {{secret:A}}-{{secret:B}}", get)
	if err != nil || out != "Bearer aaa-bbb" || len(used) != 2 {
		t.Fatalf("%q %v %v", out, used, err)
	}
	if _, _, err := Expand("{{secret:MISSING}}", get); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
	// a secret that was tampered with on disk (control chars) must not be injected
	vals["EVIL"] = "x\r\nInjected: 1"
	if _, _, err := Expand("{{secret:EVIL}}", get); err == nil {
		t.Fatal("control characters in a stored value must be refused at expansion time")
	}
	// expansion does not recurse into substituted values
	vals["C"] = "{{secret:A}}"
	if out, _, _ := Expand("{{secret:C}}", get); out != "{{secret:A}}" {
		t.Fatalf("no recursive expansion: %q", out)
	}
}
