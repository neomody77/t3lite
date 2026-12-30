package directproxy

import (
	"net/url"
	"testing"
	"time"

	"tailscale.com/tailcfg"
)

func TestResolverDirectBypassAndCache(t *testing.T) {
	proxyURL, _ := url.Parse("http://localhost:7890")
	targetURL, _ := url.Parse("https://derp.example.test/")
	now := time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)
	probes := 0

	r := NewResolver(true)
	r.now = func() time.Time { return now }
	r.baseProxy = func(*url.URL) (*url.URL, error) { return proxyURL, nil }
	r.probe = func(scheme, dialAddr, serverName string) bool {
		probes++
		if scheme != "https" || dialAddr != "derp.example.test:443" || serverName != "derp.example.test" {
			t.Fatalf("unexpected probe args: scheme=%q dialAddr=%q serverName=%q", scheme, dialAddr, serverName)
		}
		return true
	}

	got, err := r.Resolve(targetURL)
	if err != nil || got != nil {
		t.Fatalf("first Resolve = (%v, %v), want (nil, nil)", got, err)
	}
	now = now.Add(4 * time.Minute)
	got, err = r.Resolve(targetURL)
	if err != nil || got != nil {
		t.Fatalf("cached Resolve = (%v, %v), want (nil, nil)", got, err)
	}
	if probes != 1 {
		t.Fatalf("probes = %d, want 1", probes)
	}
	now = now.Add(2 * time.Minute)
	if _, err := r.Resolve(targetURL); err != nil {
		t.Fatalf("expired Resolve err: %v", err)
	}
	if probes != 2 {
		t.Fatalf("probes after expiry = %d, want 2", probes)
	}
}

func TestResolverFallbackToProxyAndShortCache(t *testing.T) {
	proxyURL, _ := url.Parse("http://localhost:7890")
	targetURL, _ := url.Parse("https://unreachable.example/")
	now := time.Date(2026, 12, 29, 4, 0, 0, 0, time.UTC)
	probes := 0

	r := NewResolver(true)
	r.now = func() time.Time { return now }
	r.baseProxy = func(*url.URL) (*url.URL, error) { return proxyURL, nil }
	r.probe = func(string, string, string) bool {
		probes++
		return false
	}

	got, err := r.Resolve(targetURL)
	if err != nil || got == nil || got.String() != proxyURL.String() {
		t.Fatalf("first Resolve = (%v, %v), want %v", got, err, proxyURL)
	}
	now = now.Add(20 * time.Second)
	got, err = r.Resolve(targetURL)
	if err != nil || got == nil || got.String() != proxyURL.String() {
		t.Fatalf("cached Resolve = (%v, %v), want %v", got, err, proxyURL)
	}
	if probes != 1 {
		t.Fatalf("probes = %d, want 1", probes)
	}
	now = now.Add(15 * time.Second)
	if _, err := r.Resolve(targetURL); err != nil {
		t.Fatalf("expired Resolve err: %v", err)
	}
	if probes != 2 {
		t.Fatalf("probes after 35s = %d, want 2", probes)
	}
}

func TestResolverNoProxySkipsProbe(t *testing.T) {
	targetURL, _ := url.Parse("https://derp.example.test/")
	probes := 0
	r := NewResolver(true)
	r.baseProxy = func(*url.URL) (*url.URL, error) { return nil, nil }
	r.probe = func(string, string, string) bool {
		probes++
		return true
	}

	got, err := r.Resolve(targetURL)
	if err != nil || got != nil {
		t.Fatalf("Resolve = (%v, %v), want (nil, nil)", got, err)
	}
	if probes != 0 {
		t.Fatalf("probes = %d, want 0", probes)
	}
}

func TestResolverRegisterDERPNodesUsesCustomPortAndIPv4(t *testing.T) {
	proxyURL, _ := url.Parse("http://localhost:7890")
	targetURL, _ := url.Parse("https://DERP.Example.test/")
	var gotDialAddr, gotServerName string

	r := NewResolver(true)
	r.baseProxy = func(*url.URL) (*url.URL, error) { return proxyURL, nil }
	r.RegisterDERPNodes([]*tailcfg.DERPRegion{
		{
			RegionID: 900,
			Nodes: []*tailcfg.DERPNode{
				{HostName: "derp.example.test", IPv4: "139.196.215.127", DERPPort: 8443},
			},
		},
	})
	r.probe = func(scheme, dialAddr, serverName string) bool {
		gotDialAddr = dialAddr
		gotServerName = serverName
		return true
	}

	got, err := r.Resolve(targetURL)
	if err != nil || got != nil {
		t.Fatalf("Resolve = (%v, %v), want (nil, nil)", got, err)
	}
	if gotDialAddr != "139.196.215.127:8443" || gotServerName != "derp.example.test" {
		t.Fatalf("probe saw (%q, %q), want (%q, %q)", gotDialAddr, gotServerName, "139.196.215.127:8443", "derp.example.test")
	}
}

func TestInstall(t *testing.T) {
	if !Install() {
		t.Fatal("expected Install() to return true")
	}
}
