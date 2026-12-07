package collector

import (
	"crypto/x509"
	"errors"
	"time"

	"github.com/miaonex/noderivo/internal/protocol"
)

func evaluateIngressCertificate(certs []*x509.Certificate, hostname string, roots *x509.CertPool, now time.Time) protocol.TLSProbeResult {
	result := protocol.TLSProbeResult{Status: "error"}
	if len(certs) == 0 {
		result.ErrorCode = "CERTIFICATE_MISSING"
		return result
	}
	leaf := certs[0]
	expiry := leaf.NotAfter.UTC()
	result.ExpiresAt = &expiry
	days := int(expiry.Sub(now).Hours() / 24)
	result.DaysRemaining = &days
	if now.Before(leaf.NotBefore) {
		result.Status = "critical"
		result.ErrorCode = "CERTIFICATE_NOT_YET_VALID"
		return result
	}
	if !now.Before(expiry) {
		result.Status = "critical"
		result.ErrorCode = "CERTIFICATE_EXPIRED"
		return result
	}
	if roots == nil {
		result.Status = "unknown"
		result.ErrorCode = "TRUST_STORE_UNAVAILABLE"
		return result
	}
	intermediates := x509.NewCertPool()
	for _, cert := range certs[1:] {
		intermediates.AddCert(cert)
	}
	_, err := leaf.Verify(x509.VerifyOptions{DNSName: hostname, Roots: roots, Intermediates: intermediates, CurrentTime: now})
	if err != nil {
		var hostErr x509.HostnameError
		if errors.As(err, &hostErr) {
			result.ErrorCode = "HOSTNAME_MISMATCH"
		} else {
			result.ErrorCode = "CERTIFICATE_UNTRUSTED"
		}
		return result
	}
	switch {
	case expiry.Sub(now) <= 7*24*time.Hour:
		result.Status = "critical"
		result.ErrorCode = "CERTIFICATE_EXPIRING"
	case expiry.Sub(now) <= 30*24*time.Hour:
		result.Status = "warning"
		result.ErrorCode = "CERTIFICATE_EXPIRING"
	default:
		result.Status = "healthy"
	}
	return result
}
