package tshell

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func startTestGateway(t *testing.T) *HostGateway {
	t.Helper()
	gw := NewHostGateway(DefaultGatewayDomain)
	if err := gw.Start(0); err != nil {
		t.Fatalf("gateway.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = gw.Shutdown(ctx)
	})
	return gw
}

func dialGatewayConnect(t *testing.T, gwPort int, target string) (net.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", gwPort), 2*time.Second)
	if err != nil {
		t.Fatalf("dial gateway: %v", err)
	}
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		conn.Close()
		t.Fatalf("write CONNECT: %v", err)
	}
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
	if err != nil {
		conn.Close()
		t.Fatalf("read CONNECT response: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		conn.Close()
		t.Fatalf("expected 200 Connection Established, got %d", resp.StatusCode)
	}
	return conn, br
}

func TestHostGatewayConnectKeepAliveAndMultiHost(t *testing.T) {
	gw := startTestGateway(t)
	gw.Register(gw.HostFor("launcher"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("launcher:" + r.URL.Path))
	}))
	gw.Register(gw.HostFor("t3lite"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("t3lite:" + r.URL.Path))
	}))
	gw.Register(gw.HostFor("notes"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("notes:" + r.URL.Path))
	}))

	// Multiple HTTP/1.1 keep-alive requests over one CONNECT tunnel.
	conn, br := dialGatewayConnect(t, gw.Port(), "t3lite.tshell.localhost:80")
	defer conn.Close()
	for _, p := range []string{"/first", "/second"} {
		if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: t3lite.tshell.localhost\r\n\r\n", p); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodGet})
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(body) != "t3lite:"+p {
			t.Fatalf("got %q want %q", string(body), "t3lite:"+p)
		}
	}

	// Sibling virtual hosts resolve independently through the same gateway.
	for _, tc := range []struct {
		host string
		want string
	}{
		{"launcher.tshell.localhost", "launcher:/state"},
		{"notes.tshell.localhost", "notes:/state"},
	} {
		c, r := dialGatewayConnect(t, gw.Port(), tc.host+":80")
		if _, err := fmt.Fprintf(c, "GET /state HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", tc.host); err != nil {
			c.Close()
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(r, &http.Request{Method: http.MethodGet})
		if err != nil {
			c.Close()
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		c.Close()
		if string(body) != tc.want {
			t.Fatalf("%s got %q want %q", tc.host, string(body), tc.want)
		}
	}

	// Unknown virtual host returns 404.
	unknownConn, unknownBr := dialGatewayConnect(t, gw.Port(), "missing.tshell.localhost:80")
	defer unknownConn.Close()
	_, _ = fmt.Fprintf(unknownConn, "GET / HTTP/1.1\r\nHost: missing.tshell.localhost\r\nConnection: close\r\n\r\n")
	unknownResp, err := http.ReadResponse(unknownBr, &http.Request{Method: http.MethodGet})
	if err != nil {
		t.Fatal(err)
	}
	unknownResp.Body.Close()
	if unknownResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown host, got %d", unknownResp.StatusCode)
	}

	// Direct HTTP Host routing works without CONNECT.
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/ping", gw.Port()), nil)
	req.Host = "notes.tshell.localhost"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	directBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(directBody) != "notes:/ping" {
		t.Fatalf("direct routing got status=%d body=%q", resp.StatusCode, string(directBody))
	}
}

func TestHostGatewayRejectsUnauthorizedConnectTargets(t *testing.T) {
	gw := startTestGateway(t)
	for _, target := range []string{
		"example.com:80",
		"example.com:443",
		"t3lite.tshell.localhost:443",
		"t3lite.tshell.localhost:8080",
	} {
		conn, err := net.DialTimeout("tcp4", fmt.Sprintf("127.0.0.1:%d", gw.Port()), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_, err = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
		if err != nil {
			conn.Close()
			t.Fatal(err)
		}
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, &http.Request{Method: http.MethodConnect})
		conn.Close()
		if err != nil {
			t.Fatalf("target %s read err: %v", target, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("target %s got %d want 403", target, resp.StatusCode)
		}
	}
}

func TestHostGatewayWebSocketThroughConnect(t *testing.T) {
	gw := startTestGateway(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		mt, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		_ = conn.Write(r.Context(), mt, data)
	}))
	defer upstream.Close()

	proxy, err := NewAppProxy(AppProxyOptions{
		AppID:      "ws-app",
		AppName:    "WS App",
		EntryType:  EntryTypeURL,
		InitialURL: upstream.URL,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proxy.Close)
	proxy.AttachOrigin(gw.OriginFor("ws-app"))
	gw.Register(gw.HostFor("ws-app"), proxy)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(dialCtx context.Context, _, addr string) (net.Conn, error) {
				conn, br := dialGatewayConnect(t, gw.Port(), addr)
				if br.Buffered() > 0 {
					return &bufferedConn{Conn: conn, r: br}, nil
				}
				return conn, nil
			},
		},
	}
	headers := http.Header{}
	headers.Set("Origin", gw.OriginFor("ws-app"))
	conn, _, err := websocket.Dial(ctx, "ws://ws-app.tshell.localhost:80/ws", &websocket.DialOptions{
		HTTPClient: client,
		HTTPHeader: headers,
	})
	if err != nil {
		t.Fatalf("websocket.Dial via gateway: %v", err)
	}
	defer conn.CloseNow()

	want := []byte("gateway-ws-ok")
	if err := conn.Write(ctx, websocket.MessageText, want); err != nil {
		t.Fatal(err)
	}
	_, got, err := conn.Read(ctx)
	if err != nil || string(got) != string(want) {
		t.Fatalf("ws echo got=%q want=%q err=%v", string(got), string(want), err)
	}
}

func TestHostGatewayShutdownDrainsQueuedConns(t *testing.T) {
	gw := NewHostGateway(DefaultGatewayDomain)
	if err := gw.Start(0); err != nil {
		t.Fatal(err)
	}
	c1, c2 := net.Pipe()
	defer c1.Close()
	if !gw.innerLn.enqueue(c2) {
		t.Fatal("expected enqueue success before shutdown")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := gw.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if gw.innerLn.enqueue(c2) {
		t.Fatal("expected enqueue rejected after shutdown")
	}
	if !strings.EqualFold(gw.Domain(), DefaultGatewayDomain) {
		t.Fatalf("unexpected domain: %s", gw.Domain())
	}
}
