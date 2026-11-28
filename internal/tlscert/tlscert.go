// Package tlscert makes and loads the server's self-signed certificate.
// Devices trust it by its fingerprint (SPEC.md §3a), not by a CA.
package tlscert

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Files inside the data folder.
const (
	Dir      = "tls"
	CertFile = "server.crt"
	KeyFile  = "server.key"
)

// CertValidity is how long a new certificate is valid.
const CertValidity = 10 * 365 * 24 * time.Hour

// LoadOrCreate returns the certificate in <dataDir>/tls, making one first
// if there is none. created reports whether it was made now.
func LoadOrCreate(dataDir string) (cert tls.Certificate, created bool, err error) {
	dir := filepath.Join(dataDir, Dir)
	certPath, keyPath := filepath.Join(dir, CertFile), filepath.Join(dir, KeyFile)
	_, certErr := os.Stat(certPath)
	_, keyErr := os.Stat(keyPath)
	switch {
	case certErr == nil && keyErr == nil:
		cert, err = tls.LoadX509KeyPair(certPath, keyPath)
		if err != nil {
			return cert, false, fmt.Errorf("tls: %s is unreadable (delete the %s folder to make a new certificate; paired devices must then pair again): %w", dir, Dir, err)
		}
		return cert, false, nil
	case errors.Is(certErr, os.ErrNotExist) && errors.Is(keyErr, os.ErrNotExist):
	default:
		return cert, false, fmt.Errorf("tls: only one of %s and %s exists in %s; delete the other to make a new certificate", CertFile, KeyFile, dir)
	}
	certPEM, keyPEM, err := create(time.Now())
	if err != nil {
		return cert, false, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return cert, false, err
	}
	// Key first: a crash between the two leaves "only the key", which the
	// check above reports instead of silently making a second certificate.
	if err := writeAtomic(keyPath, keyPEM, 0o600); err != nil {
		return cert, false, err
	}
	if err := writeAtomic(certPath, certPEM, 0o644); err != nil {
		return cert, false, err
	}
	cert, err = tls.X509KeyPair(certPEM, keyPEM)
	return cert, true, err
}

// Load reads the certificate in <dataDir>/tls without making one.
func Load(dataDir string) (tls.Certificate, error) {
	dir := filepath.Join(dataDir, Dir)
	cert, err := tls.LoadX509KeyPair(filepath.Join(dir, CertFile), filepath.Join(dir, KeyFile))
	if err != nil {
		return cert, fmt.Errorf("tls: no usable server certificate in %s (has the server started here?): %w", dir, err)
	}
	return cert, nil
}

// Fingerprint is the SHA-256 of a certificate's DER bytes, in lowercase hex.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// MismatchError: the server answered with another certificate than the
// paired one. Either the server was set up again (new certificate), or a
// program on this computer opens the connection to read it (antivirus
// HTTPS scanning hands over its own copy of the certificate).
type MismatchError struct{ Got, Want, Issuer string }

func (e *MismatchError) Error() string {
	return fmt.Sprintf("tls: the server's certificate is not the paired one (fingerprint %s, issued by %q, expected %s)", e.Got, e.Issuer, e.Want)
}

// Pinned returns a TLS client config that accepts only the certificate with
// this fingerprint, whatever name or address it is reached by.
func Pinned(fingerprint string) *tls.Config {
	want := strings.ToLower(strings.ReplaceAll(fingerprint, ":", ""))
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		// The chain and name checks are replaced by the pin below.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("tls: the server sent no certificate")
			}
			if got := Fingerprint(cs.PeerCertificates[0].Raw); got != want {
				return &MismatchError{Got: got, Want: want, Issuer: cs.PeerCertificates[0].Issuer.String()}
			}
			return nil
		},
	}
}

func create(now time.Time) (certPEM, keyPEM []byte, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, nil, err
	}
	host, _ := os.Hostname()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "leftoff server", Organization: []string{"leftoff"}},
		NotBefore:             now.Add(-time.Hour), // tolerate a slightly slow client clock
		NotAfter:              now.Add(CertValidity),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{"localhost"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1), net.IPv6loopback},
	}
	if host != "" && host != "localhost" {
		tmpl.DNSNames = append(tmpl.DNSNames, host)
	}
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if ipn, ok := a.(*net.IPNet); ok && !ipn.IP.IsLoopback() && !ipn.IP.IsLinkLocalUnicast() {
				tmpl.IPAddresses = append(tmpl.IPAddresses, ipn.IP)
			}
		}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			os.Remove(tmp)
		}
	}()
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}
