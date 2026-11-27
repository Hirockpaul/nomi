package guest

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildCABundleAppendsCAAndKeepsSystemRoots(t *testing.T) {
	dir := t.TempDir()
	sys := filepath.Join(dir, "sys.crt")
	ca := filepath.Join(dir, "ca.crt")
	dest := filepath.Join(dir, "nested", "bundle.crt")
	os.WriteFile(sys, []byte("-----BEGIN CERTIFICATE-----\nSYSTEM\n-----END CERTIFICATE-----\n"), 0o644)
	os.WriteFile(ca, []byte("-----BEGIN CERTIFICATE-----\nNOMI\n-----END CERTIFICATE-----\n"), 0o644)
	if err := BuildCABundle(sys, ca, dest); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(dest)
	if !strings.Contains(string(b), "SYSTEM") || !strings.Contains(string(b), "NOMI") || strings.Index(string(b), "SYSTEM") > strings.Index(string(b), "NOMI") {
		t.Fatalf("bundle: %q", b)
	}
	os.WriteFile(ca, nil, 0o644)
	if err := BuildCABundle(sys, ca, dest); err == nil {
		t.Fatal("an empty CA file must be refused")
	}
	if err := BuildCABundle(filepath.Join(dir, "missing"), ca, dest); err == nil {
		t.Fatal("a missing system bundle must be an error")
	}
}

func TestCAEnvCoversCommonTools(t *testing.T) {
	env := strings.Join(CAEnv("/b.crt", "/ca.crt"), " ")
	for _, want := range []string{"SSL_CERT_FILE=/b.crt", "CURL_CA_BUNDLE=/b.crt", "REQUESTS_CA_BUNDLE=/b.crt", "GIT_SSL_CAINFO=/b.crt", "PIP_CERT=/b.crt", "NODE_EXTRA_CA_CERTS=/ca.crt"} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %s", want)
		}
	}
	srv := newTestServer(t)
	srv.ExtraEnv = CAEnv("/b.crt", "/ca.crt")
	if !strings.Contains(strings.Join(srv.env(), " "), "SSL_CERT_FILE=/b.crt") {
		t.Fatal("ExtraEnv must reach commands the guest runs")
	}
}
