package mobile

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"syscall"
)

// Client logs mix background probes and relay retries, so they cannot identify
// the error that terminated Open. Do not retain or format their secret-bearing text.
type openDiagnostics struct{}

func (*openDiagnostics) logf(string, ...any) {}

func terminalDiagnosticCause(err error) string {
	var dns *net.DNSError
	var verification *tls.CertificateVerificationError
	var authority x509.UnknownAuthorityError
	var hostname x509.HostnameError
	var certificate x509.CertificateInvalidError
	var roots x509.SystemRootsError
	var record tls.RecordHeaderError
	var alert tls.AlertError
	var network net.Error
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline_exceeded"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.As(err, &dns):
		return "dns_failed"
	case errors.As(err, &verification), errors.As(err, &authority), errors.As(err, &hostname), errors.As(err, &certificate), errors.As(err, &roots):
		return "tls_certificate_failed"
	case errors.As(err, &record), errors.As(err, &alert):
		return "tls_failed"
	case errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTUNREACH):
		return "network_unreachable"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection_refused"
	case errors.Is(err, syscall.ETIMEDOUT), errors.As(err, &network) && network.Timeout():
		return "network_timeout"
	default:
		return "transport_failed"
	}
}

func (*openDiagnostics) failure(stage string, err error) error {
	if stage != "peer_registration" && stage != "service_dial" {
		return errors.New("tailcat open failed: native_exception")
	}
	return errors.New("tailcat open failed: " + stage + "/" + terminalDiagnosticCause(err))
}
