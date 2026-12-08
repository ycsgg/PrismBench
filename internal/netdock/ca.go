package netdock

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// EphemeralCA holds an in-memory ECDSA P-256 Root CA and dynamically mints
// cached leaf certificates for HTTPS MITM interception.
type EphemeralCA struct {
	rootCert *x509.Certificate
	rootKey  *ecdsa.PrivateKey
	rootPEM  []byte

	mu    sync.RWMutex
	cache map[string]*tls.Certificate
}

// NewEphemeralCA generates a fresh ephemeral ECDSA P-256 Root CA in memory.
func NewEphemeralCA() (*EphemeralCA, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate CA key: %w", err)
	}

	serial, err := randomSerial()
	if err != nil {
		return nil, fmt.Errorf("generate CA serial: %w", err)
	}

	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{"PrismBench NetDock Ephemeral CA"},
			CommonName:   "PrismBench NetDock Ephemeral Root CA",
		},
		NotBefore:             now.Add(-1 * time.Hour),
		NotAfter:              now.Add(365 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            1,
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		return nil, fmt.Errorf("create CA certificate: %w", err)
	}
	parsed, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse CA certificate: %w", err)
	}

	pemBytes := pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE",
		Bytes: der,
	})

	return &EphemeralCA{
		rootCert: parsed,
		rootKey:  priv,
		rootPEM:  pemBytes,
		cache:    make(map[string]*tls.Certificate),
	}, nil
}

// CertPEM returns a copy of the Root CA PEM bytes.
func (ca *EphemeralCA) CertPEM() []byte {
	out := make([]byte, len(ca.rootPEM))
	copy(out, ca.rootPEM)
	return out
}

// WriteCertPEM writes the Root CA certificate PEM to path, creating parent directories if needed.
func (ca *EphemeralCA) WriteCertPEM(path string) error {
	if strings.TrimSpace(path) == "" {
		return nil
	}
	dir := filepath.Dir(path)
	if dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("mkdir for ca_cert_out %q: %w", dir, err)
		}
	}
	if err := os.WriteFile(path, ca.rootPEM, 0o644); err != nil {
		return fmt.Errorf("write ca_cert_out %q: %w", path, err)
	}
	return nil
}

// GetCertificate returns a cached or freshly minted leaf TLS certificate signed by the Root CA
// for the given host (hostname or IP, with or without port).
func (ca *EphemeralCA) GetCertificate(host string) (*tls.Certificate, error) {
	clean := normalizeCertHost(host)
	if clean == "" {
		return nil, fmt.Errorf("empty host for leaf certificate")
	}

	ca.mu.RLock()
	if cert, ok := ca.cache[clean]; ok {
		ca.mu.RUnlock()
		return cert, nil
	}
	ca.mu.RUnlock()

	cert, err := ca.mintLeaf(clean)
	if err != nil {
		return nil, err
	}

	ca.mu.Lock()
	// Simple cap to avoid unbounded memory growth over long sessions.
	if len(ca.cache) > 4096 {
		ca.cache = make(map[string]*tls.Certificate)
	}
	ca.cache[clean] = cert
	ca.mu.Unlock()
	return cert, nil
}

func (ca *EphemeralCA) mintLeaf(host string) (*tls.Certificate, error) {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate leaf key for %q: %w", host, err)
	}
	serial, err := randomSerial()
	if err != nil {
		return nil, fmt.Errorf("generate leaf serial for %q: %w", host, err)
	}

	now := time.Now().UTC()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			Organization: []string{"PrismBench NetDock"},
			CommonName:   host,
		},
		NotBefore:             now.Add(-1 * time.Hour),
		NotAfter:              now.Add(30 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
	}

	if ip := net.ParseIP(host); ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	} else {
		tmpl.DNSNames = []string{host}
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.rootCert, &priv.PublicKey, ca.rootKey)
	if err != nil {
		return nil, fmt.Errorf("sign leaf cert for %q: %w", host, err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("parse leaf cert for %q: %w", host, err)
	}

	return &tls.Certificate{
		Certificate: [][]byte{der, ca.rootCert.Raw},
		PrivateKey:  priv,
		Leaf:        leaf,
	}, nil
}

func normalizeCertHost(hostport string) string {
	h := strings.TrimSpace(hostport)
	if h == "" {
		return ""
	}
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	h = strings.TrimSuffix(strings.ToLower(h), ".")
	return h
}

func randomSerial() (*big.Int, error) {
	limit := new(big.Int).Lsh(big.NewInt(1), 128)
	return rand.Int(rand.Reader, limit)
}
