// Package mobile is the gomobile binding surface. Only primitive values cross JNI/Objective-C.
package mobile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/t3tools/t3-tailcat/internal/directproxy"
	"github.com/t3tools/t3-tailcat/internal/forward"
	"github.com/t3tools/t3-tailcat/internal/mssclamp"
	"github.com/tailscale/tailcat"
	"tailscale.com/types/key"
)

func init() {
	log.SetOutput(io.Discard)
	directproxy.Install()
}

var sessions = struct {
	sync.Mutex
	items map[string]*session
}{items: make(map[string]*session)}

type session struct {
	client    *tailcat.Client
	forward   *forward.Listener
	cancel    context.CancelFunc
	closeOnce sync.Once
	closeErr  error
}

func CreateIdentity() (string, error) {
	b, err := key.NewNode().MarshalText()
	return string(b), err
}

func validHandle(handle string) bool {
	if len(handle) != 32 {
		return false
	}
	_, err := hex.DecodeString(handle)
	return err == nil
}

func Open(address string, remotePort int, identity string) (string, error) {
	if remotePort < 1 || remotePort > 65535 {
		return "", errors.New("invalid remote port")
	}
	if len(address) > 16384 || !strings.HasPrefix(address, "tc") {
		return "", errors.New("invalid tailcat address")
	}
	ci, err := tailcat.ParseAddr(tailcat.Addr(address))
	if err != nil || len(ci.Region) != 1 || ci.ServerPublic.IsZero() || ci.ServerDiscoPublic.IsZero() || ci.PresharedKey.IsZero() {
		return "", errors.New("a complete current tailcat address with a preshared key is required")
	}
	directproxy.RegisterDERPNodes(ci.Region)
	var k key.NodePrivate
	if len(identity) != len("privkey:")+64 || k.UnmarshalText([]byte(identity)) != nil || k.IsZero() {
		return "", errors.New("invalid client identity")
	}
	client := tailcat.NewClient(tailcat.Addr(address))
	client.Key = k
	diagnostics := new(openDiagnostics)
	client.Logf = diagnostics.logf
	ctx, cancel := context.WithCancel(context.Background())
	probeCtx, probeCancel := context.WithTimeout(ctx, 20*time.Second)
	// DialTCPPort calls Ping on a fresh client. Share its original deadline while
	// separating registration failures from failures dialing the advertised service.
	if _, err := client.Ping(probeCtx); err != nil {
		failure := diagnostics.failure("peer_registration", err)
		probeCancel()
		cancel()
		client.Close()
		return "", failure
	}
	mssclamp.Install(client, mssclamp.SafeOverlayTCPMSS)
	probe, err := client.DialTCPPort(probeCtx, uint16(remotePort))
	probeCancel()
	if err != nil {
		failure := diagnostics.failure("service_dial", err)
		cancel()
		client.Close()
		return "", failure
	}
	probe.Close()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		cancel()
		client.Close()
		return "", errors.New("local listener failed")
	}
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		listener.Close()
		cancel()
		client.Close()
		return "", errors.New("handle generation failed")
	}
	handle := hex.EncodeToString(random[:])
	f := forward.New(ctx, listener, func(ctx context.Context) (net.Conn, error) { return client.DialTCPPort(ctx, uint16(remotePort)) })
	sessions.Lock()
	sessions.items[handle] = &session{client: client, forward: f, cancel: cancel}
	sessions.Unlock()
	out, _ := json.Marshal(struct {
		Handle      string `json:"handle"`
		HTTPBaseURL string `json:"httpBaseUrl"`
	}{handle, "http://" + listener.Addr().String()})
	return string(out), nil
}

func Close(handle string) error {
	if !validHandle(handle) {
		return errors.New("invalid tailcat handle")
	}
	sessions.Lock()
	s := sessions.items[handle]
	sessions.Unlock()
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() {
		s.cancel()
		s.forward.Close()
		s.closeErr = s.client.Close()
	})
	sessions.Lock()
	if sessions.items[handle] == s {
		delete(sessions.items, handle)
	}
	sessions.Unlock()
	return s.closeErr
}

func Path(handle string) (string, error) {
	if !validHandle(handle) {
		return "", errors.New("invalid tailcat handle")
	}
	sessions.Lock()
	s := sessions.items[handle]
	sessions.Unlock()
	if s == nil {
		return "", errors.New("tailcat handle is closed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := s.client.DiscoPing(ctx)
	kind := "unknown"
	out := map[string]any{"kind": kind}
	if err == nil && result != nil && result.Err == "" {
		if result.Endpoint != "" {
			kind = "direct"
		} else if result.DERPRegionID != 0 {
			kind = "relay"
		}
		out["kind"] = kind
		if result.LatencySeconds > 0 {
			out["latencyMs"] = result.LatencySeconds * 1000
		}
	}
	encoded, _ := json.Marshal(out)
	return string(encoded), nil
}

func CloseAll() {
	sessions.Lock()
	handles := make([]string, 0, len(sessions.items))
	for h := range sessions.items {
		handles = append(handles, h)
	}
	sessions.Unlock()
	for _, h := range handles {
		Close(h)
	}
}
