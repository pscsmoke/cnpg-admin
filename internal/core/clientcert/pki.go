package clientcert

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"time"
)

// Keys in the Secrets this package reads and writes. They are the ones CNPG
// and kubernetes.io/tls Secrets use.
const (
	keyCACert  = "ca.crt"
	keyCAKey   = "ca.key"
	keyTLSCert = "tls.crt"
	keyTLSKey  = "tls.key"
)

// backdate is how far before now a new certificate becomes valid, so a
// server whose clock is a little behind still accepts it (CNPG uses 5
// minutes too).
const backdate = 5 * time.Minute

// authority is a CA that can sign: the cluster's client CA.
type authority struct {
	cert *x509.Certificate
	key  any
}

// parseAuthority reads a CA certificate and its private key, and checks
// that they belong together.
func parseAuthority(certPEM, keyPEM []byte) (*authority, error) {
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("the CA certificate and key do not form a pair: %w", err)
	}
	cert, err := firstCert(certPEM)
	if err != nil {
		return nil, err
	}
	if !cert.IsCA {
		return nil, errors.New("the CA certificate is not a CA (basicConstraints CA:FALSE)")
	}
	return &authority{cert: cert, key: pair.PrivateKey}, nil
}

// firstCert parses the first CERTIFICATE block of PEM data.
func firstCert(data []byte) (*x509.Certificate, error) {
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			return nil, errors.New("no PEM certificate found")
		}
		if b.Type == "CERTIFICATE" {
			return x509.ParseCertificate(b.Bytes)
		}
	}
}

// issued is a new key and certificate, PEM encoded.
type issued struct {
	certPEM []byte
	keyPEM  []byte
	cert    *x509.Certificate
}

// sign makes a new P-256 key and a client certificate for user, valid from
// now (less backdate) for lifetime, capped at the CA's own expiry. It is
// what kubectl cnpg certificate makes: CN = user, extended key usage client
// auth.
func (a *authority) sign(user string, now time.Time, lifetime time.Duration) (*issued, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, fmt.Errorf("making a serial number: %w", err)
	}
	notBefore := now.Add(-backdate)
	notAfter := notBefore.Add(lifetime)
	if notAfter.After(a.cert.NotAfter) {
		notAfter = a.cert.NotAfter
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: user},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyAgreement,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, &key.PublicKey, a.key)
	if err != nil {
		return nil, fmt.Errorf("signing the certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	return &issued{
		certPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		keyPEM:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
		cert:    cert,
	}, nil
}

// signedBy reports whether cert is a client certificate signed by ca.
// Validity dates are ignored: an expired certificate is still one of the
// cluster's, and the operator renews its CA in place with the same key.
func signedBy(cert, ca *x509.Certificate) bool {
	if ca == nil || cert.IsCA {
		return false
	}
	if !bytes.Equal(cert.RawIssuer, ca.RawSubject) || cert.CheckSignatureFrom(ca) != nil {
		return false
	}
	if len(cert.ExtKeyUsage) == 0 {
		return true
	}
	for _, u := range cert.ExtKeyUsage {
		if u == x509.ExtKeyUsageClientAuth || u == x509.ExtKeyUsageAny {
			return true
		}
	}
	return false
}

// serialHex prints a serial number the way openssl does, in hex.
func serialHex(n *big.Int) string {
	if n == nil {
		return ""
	}
	return hex.EncodeToString(n.Bytes())
}
