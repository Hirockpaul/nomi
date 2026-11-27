package guest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Paths used inside the guest for the Nomi egress CA.
const (
	CACertPath   = "/etc/nomi-ca/ca.crt"
	CABundlePath = "/home/agent/.nomi/ca-bundle.crt"
	NSSDBDir     = "/home/agent/.pki/nssdb"
	SystemBundle = "/etc/ssl/certs/ca-certificates.crt"
)

// BuildCABundle writes dest = the system CA bundle + the Nomi CA. Tools that
// take a bundle path through an environment variable (curl, Python requests,
// git, pip) can then trust both public sites and Nomi-intercepted hosts.
func BuildCABundle(systemBundle, caCert, dest string) error {
	sys, err := os.ReadFile(systemBundle)
	if err != nil {
		return fmt.Errorf("read system bundle: %w", err)
	}
	ca, err := os.ReadFile(caCert)
	if err != nil {
		return fmt.Errorf("read Nomi CA: %w", err)
	}
	if len(ca) == 0 {
		return errors.New("Nomi CA file is empty")
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out := append(append(append([]byte{}, sys...), '\n'), ca...)
	tmp := dest + ".tmp"
	if err := os.WriteFile(tmp, out, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dest)
}

// CAEnv returns the environment variables that point common tools at bundle
// (and at the lone CA file for Node, which adds to its built-in roots).
func CAEnv(bundle, caCert string) []string {
	return []string{
		"SSL_CERT_FILE=" + bundle,
		"CURL_CA_BUNDLE=" + bundle,
		"REQUESTS_CA_BUNDLE=" + bundle,
		"GIT_SSL_CAINFO=" + bundle,
		"PIP_CERT=" + bundle,
		"NODE_EXTRA_CA_CERTS=" + caCert,
	}
}
