package directproxy

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"tailscale.com/net/tshttpproxy"
	"tailscale.com/tailcfg"
)

const (
	directCacheTTL = 5 * time.Minute
	proxyCacheTTL  = 30 * time.Second
)

type derpTarget struct {
	dialAddr   string
	serverName string
}

type cacheEntry struct {
	direct    bool
	expiresAt time.Time
}

type Resolver struct {
	baseProxy func(*url.URL) (*url.URL, error)
	probe     func(scheme, dialAddr, serverName string) bool
	now       func() time.Time

	derpMu    sync.RWMutex
	derpNodes map[string]derpTarget
	cache     sync.Map
}

func NewResolver(allowSelfSignedTLS bool) *Resolver {
	return &Resolver{
		baseProxy: func(u *url.URL) (*url.URL, error) {
			return http.ProxyFromEnvironment(&http.Request{Method: http.MethodGet, URL: u})
		},
		probe: func(scheme, dialAddr, serverName string) bool {
			return defaultProbe(scheme, dialAddr, serverName, allowSelfSignedTLS)
		},
		now:       time.Now,
		derpNodes: make(map[string]derpTarget),
	}
}

func defaultProbe(scheme, dialAddr, serverName string, allowSelfSignedTLS bool) bool {
	switch scheme {
	case "https", "wss":
		conn, err := tls.DialWithDialer(
			&net.Dialer{Timeout: 600 * time.Millisecond},
			"tcp",
			dialAddr,
			&tls.Config{
				ServerName:         serverName,
				InsecureSkipVerify: allowSelfSignedTLS,
				MinVersion:         tls.VersionTLS12,
			},
		)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	case "http", "ws":
		conn, err := net.DialTimeout("tcp", dialAddr, 400*time.Millisecond)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	default:
		return false
	}
}

func isLoopbackHost(host string) bool {
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func defaultPort(scheme string) string {
	switch scheme {
	case "https", "wss":
		return "443"
	case "http", "ws":
		return "80"
	default:
		return ""
	}
}

func (r *Resolver) RegisterDERPNodes(regions []*tailcfg.DERPRegion) {
	if len(regions) == 0 {
		return
	}
	r.derpMu.Lock()
	defer r.derpMu.Unlock()
	for _, reg := range regions {
		if reg == nil {
			continue
		}
		for _, n := range reg.Nodes {
			if n == nil || n.STUNOnly {
				continue
			}
			host := strings.ToLower(strings.TrimSpace(n.HostName))
			if host == "" {
				continue
			}
			port := n.DERPPort
			if port <= 0 || port > 65535 {
				port = 443
			}
			dialHost := host
			if rawIP := strings.TrimSpace(n.IPv4); rawIP != "" {
				if ip := net.ParseIP(rawIP); ip != nil && ip.To4() != nil {
					dialHost = ip.String()
				}
			}
			r.derpNodes[host] = derpTarget{
				dialAddr:   net.JoinHostPort(dialHost, strconv.Itoa(port)),
				serverName: host,
			}
		}
	}
}

func (r *Resolver) Resolve(u *url.URL) (*url.URL, error) {
	if u == nil {
		return nil, nil
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" || isLoopbackHost(host) {
		return nil, nil
	}
	proxyURL, err := r.baseProxy(u)
	if err != nil || proxyURL == nil {
		return proxyURL, err
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	var dialAddr, serverName string
	r.derpMu.RLock()
	override, hasOverride := r.derpNodes[host]
	r.derpMu.RUnlock()
	if hasOverride {
		dialAddr = override.dialAddr
		serverName = override.serverName
	} else {
		port := u.Port()
		if port == "" {
			port = defaultPort(scheme)
		}
		if port == "" {
			return proxyURL, nil
		}
		dialAddr = net.JoinHostPort(host, port)
		if net.ParseIP(host) == nil {
			serverName = host
		}
	}
	key := scheme + "://" + dialAddr + "|" + serverName + "|" + proxyURL.String()
	now := r.now()
	if cached, ok := r.cache.Load(key); ok {
		entry := cached.(cacheEntry)
		if now.Before(entry.expiresAt) {
			if entry.direct {
				return nil, nil
			}
			return proxyURL, nil
		}
	}
	direct := r.probe(scheme, dialAddr, serverName)
	ttl := proxyCacheTTL
	if direct {
		ttl = directCacheTTL
	}
	r.cache.Store(key, cacheEntry{direct: direct, expiresAt: now.Add(ttl)})
	if direct {
		return nil, nil
	}
	return proxyURL, nil
}

// derphttp performs its own certificate/CertName verification on the real connection;
// allowSelfSignedTLS lets direct-reachability probes succeed for custom DERP nodes.
var (
	defaultResolver = NewResolver(true)
	installOnce     sync.Once
	installOK       bool
)

func Install() bool {
	installOnce.Do(func() {
		installOK = tshttpproxy.SetProxyFunc(defaultResolver.Resolve) == nil
	})
	return installOK
}

func RegisterDERPNodes(regions []*tailcfg.DERPRegion) {
	defaultResolver.RegisterDERPNodes(regions)
}
