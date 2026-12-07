package collector

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"math/big"
	"testing"
	"time"
)

func TestIngressCertificateStatuses(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTemplate := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Hour), NotAfter: now.Add(365 * 24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	makeLeaf := func(notBefore, notAfter time.Time) *x509.Certificate {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tpl := &x509.Certificate{SerialNumber: big.NewInt(notAfter.Unix()), NotBefore: notBefore, NotAfter: notAfter, DNSNames: []string{"api.example.com"}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
		der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &key.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		return cert
	}
	cases := []struct {
		name          string
		before, after time.Time
		hostname      string
		roots         *x509.CertPool
		status, code  string
	}{
		{"healthy", now.Add(-time.Hour), now.Add(31 * 24 * time.Hour), "api.example.com", roots, "healthy", ""},
		{"warning", now.Add(-time.Hour), now.Add(30 * 24 * time.Hour), "api.example.com", roots, "warning", "CERTIFICATE_EXPIRING"},
		{"critical", now.Add(-time.Hour), now.Add(7 * 24 * time.Hour), "api.example.com", roots, "critical", "CERTIFICATE_EXPIRING"},
		{"expired", now.Add(-48 * time.Hour), now.Add(-time.Hour), "api.example.com", roots, "critical", "CERTIFICATE_EXPIRED"},
		{"not-yet-valid", now.Add(time.Hour), now.Add(40 * 24 * time.Hour), "api.example.com", roots, "critical", "CERTIFICATE_NOT_YET_VALID"},
		{"mismatch", now.Add(-time.Hour), now.Add(40 * 24 * time.Hour), "other.example.com", roots, "error", "HOSTNAME_MISMATCH"},
		{"untrusted", now.Add(-time.Hour), now.Add(40 * 24 * time.Hour), "api.example.com", x509.NewCertPool(), "error", "CERTIFICATE_UNTRUSTED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := evaluateIngressCertificate([]*x509.Certificate{makeLeaf(tc.before, tc.after)}, tc.hostname, tc.roots, now)
			if got.Status != tc.status || got.ErrorCode != tc.code {
				t.Fatalf("status=%s code=%s want %s/%s", got.Status, got.ErrorCode, tc.status, tc.code)
			}
		})
	}
}
