package mobile

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
)

type diagnosticTimeout struct{ secret string }

func (e diagnosticTimeout) Error() string { return e.secret }
func (diagnosticTimeout) Timeout() bool   { return true }
func (diagnosticTimeout) Temporary() bool { return true }

func TestOpenDiagnosticsPreserveStageWithoutSecrets(t *testing.T) {
	secret := "tc-private-capability/privkey:secret-session"
	cases := []struct {
		name string
		err  error
		code string
	}{
		{"deadline", fmt.Errorf("%s: %w", secret, context.DeadlineExceeded), "deadline_exceeded"},
		{"canceled", fmt.Errorf("%s: %w", secret, context.Canceled), "canceled"},
		{"dns", fmt.Errorf("wrapped: %w", &net.DNSError{Err: "no such host", Name: secret}), "dns_failed"},
		{"dns timeout", &net.DNSError{Err: secret, IsTimeout: true}, "dns_failed"},
		{"certificate", x509.UnknownAuthorityError{Cert: &x509.Certificate{}}, "tls_certificate_failed"},
		{"certificate verification", &tls.CertificateVerificationError{Err: errors.New(secret)}, "tls_certificate_failed"},
		{"tls record", tls.RecordHeaderError{Msg: secret}, "tls_failed"},
		{"tls alert", fmt.Errorf("%s: %w", secret, tls.AlertError(40)), "tls_failed"},
		{"route", &net.OpError{Op: "dial", Err: fmt.Errorf("%s: %w", secret, syscall.ENETUNREACH)}, "network_unreachable"},
		{"host route", fmt.Errorf("%s: %w", secret, syscall.EHOSTUNREACH), "network_unreachable"},
		{"refused", fmt.Errorf("%s: %w", secret, syscall.ECONNREFUSED), "connection_refused"},
		{"timeout", diagnosticTimeout{secret}, "network_timeout"},
		{"syscall timeout", fmt.Errorf("%s: %w", secret, syscall.ETIMEDOUT), "network_timeout"},
		{"unknown", errors.New(secret), "transport_failed"},
		{"untyped DNS text", errors.New("no such host: " + secret), "transport_failed"},
		{"untyped TLS text", errors.New("tls: x509: " + secret), "transport_failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := new(openDiagnostics)
			for _, stage := range []string{"peer_registration", "service_dial"} {
				got := d.failure(stage, tc.err).Error()
				want := "tailcat open failed: " + stage + "/" + tc.code
				if got != want || strings.Contains(got, secret) {
					t.Fatalf("unsafe or incorrect diagnostic: %q", got)
				}
			}
		})
	}
}

func TestOpenDiagnosticsTerminalFailureOverridesHistoricalRelayLogs(t *testing.T) {
	d := new(openDiagnostics)
	d.logf("magicsock: derp connection: %v", errors.New("x509: certificate signed by unknown authority; tc-secret"))
	d.logf("netcheck: DNS lookup error: %v", errors.New("no such host private-session"))
	d.logf("dial: %v", errors.New("i/o timeout for private-session"))
	got := d.failure("service_dial", context.DeadlineExceeded).Error()
	if got != "tailcat open failed: service_dial/deadline_exceeded" {
		t.Fatalf("historical relay log overrode terminal failure: %q", got)
	}
	// A later operation cannot inherit either the logs or the preceding terminal error.
	if got := d.failure("peer_registration", context.Canceled).Error(); got != "tailcat open failed: peer_registration/canceled" {
		t.Fatal(got)
	}
	if got := d.failure("service_dial", errors.New("private unknown error")).Error(); got != "tailcat open failed: service_dial/transport_failed" {
		t.Fatal(got)
	}
	if got := d.failure("tc-secret-stage", errors.New("tc-secret")).Error(); got != "tailcat open failed: native_exception" {
		t.Fatal("unsafe stage", got)
	}
}

func TestOpenDiagnosticsConcurrentBackgroundLogsDoNotChangeTerminalFailure(t *testing.T) {
	d := new(openDiagnostics)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			d.logf("netcheck: DNS lookup error: %s", "secret-capability")
			if got := d.failure("peer_registration", &net.DNSError{Err: "private", Name: "secret"}).Error(); got != "tailcat open failed: peer_registration/dns_failed" {
				t.Error(got)
			}
		})
		wg.Go(func() {
			d.logf("TLS handshake failed: %s", "private-identity")
			if got := d.failure("service_dial", context.DeadlineExceeded).Error(); got != "tailcat open failed: service_dial/deadline_exceeded" {
				t.Error(got)
			}
		})
	}
	wg.Wait()
}
