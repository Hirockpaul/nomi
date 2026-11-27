package egress

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// CAStore keeps one certificate authority per agent. The CA exists only so the
// proxy can present a valid certificate to that agent's computer for hosts with
// credential-injection rules. The private key never leaves the proxy side: the
// guest receives only ca.crt.
type CAStore struct{ Dir string }

func (s CAStore) agentDir(agent string) string { return filepath.Join(s.Dir, agent) }

// CertPath is the agent's public CA certificate (mounted into the guest).
func (s CAStore) CertPath(agent string) string { return filepath.Join(s.agentDir(agent), "ca.crt") }

// Ensure creates the agent's CA if missing and returns the certificate path.
func (s CAStore) Ensure(agent string) (string, error) {
	cert := s.CertPath(agent)
	if _, err := os.Stat(cert); err == nil {
		return cert, nil
	}
	certPEM, keyPEM, err := GenerateCA(agent)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(s.agentDir(agent), 0o700); err != nil {
		return "", err
	}
	// Key first, certificate last: the certificate's presence means "complete".
	if err := os.WriteFile(filepath.Join(s.agentDir(agent), "ca.key"), keyPEM, 0o600); err != nil {
		return "", err
	}
	tmp := cert + ".tmp"
	if err := os.WriteFile(tmp, certPEM, 0o644); err != nil {
		return "", err
	}
	return cert, os.Rename(tmp, cert)
}

// Remove deletes the agent's CA (certificate and key).
func (s CAStore) Remove(agent string) error { return os.RemoveAll(s.agentDir(agent)) }

// GenerateCA creates a new P-256 CA valid for five years.
func GenerateCA(agent string) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := randSerial()
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "Nomi egress CA (" + agent + ")", Organization: []string{"Nomi"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(5, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), nil
}

func randSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

// Signer issues short-lived leaf certificates for intercepted hosts.
type Signer struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey

	mu    sync.Mutex
	cache map[string]*tls.Certificate
}

// LoadSigner reads an agent's CA from dir (ca.crt + ca.key).
func LoadSigner(dir string) (*Signer, error) {
	certPEM, err := os.ReadFile(filepath.Join(dir, "ca.crt"))
	if err != nil {
		return nil, err
	}
	keyPEM, err := os.ReadFile(filepath.Join(dir, "ca.key"))
	if err != nil {
		return nil, err
	}
	cb, _ := pem.Decode(certPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || kb == nil {
		return nil, errors.New("CA files are not valid PEM")
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParseECPrivateKey(kb.Bytes)
	if err != nil {
		return nil, err
	}
	return &Signer{cert: cert, key: key, cache: map[string]*tls.Certificate{}}, nil
}

// Leaf returns a certificate for host, signed by the CA (cached while valid).
func (s *Signer) Leaf(host string) (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.cache[host]; ok && time.Until(c.Leaf.NotAfter) > time.Hour {
		return c, nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := randSerial()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: host},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, s.cert, &key.PublicKey, s.key)
	if err != nil {
		return nil, fmt.Errorf("sign leaf for %s: %w", host, err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	c := &tls.Certificate{Certificate: [][]byte{der, s.cert.Raw}, PrivateKey: key, Leaf: leaf}
	s.cache[host] = c
	return c, nil
}
