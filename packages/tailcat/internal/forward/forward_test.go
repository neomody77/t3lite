package forward

import (
	"bytes"
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

func TestHalfClosePreservesResponseAndConcurrentClose(t *testing.T) {
	backend, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	backendDone := make(chan error, 1)
	go func() {
		conn, err := backend.Accept()
		if err != nil {
			backendDone <- err
			return
		}
		defer conn.Close()
		request, err := io.ReadAll(conn)
		if err == nil {
			_, err = conn.Write(append([]byte("response:"), request...))
		}
		backendDone <- err
	}()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := New(t.Context(), listener, func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", backend.Addr().String())
	})
	defer f.Close()
	conn, err := net.Dial("tcp", f.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err = conn.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	if err = conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	response, err := io.ReadAll(conn)
	if err != nil || string(response) != "response:request" {
		t.Fatal("half-close lost the response", err)
	}
	if err = <-backendDone; err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() { f.Close() })
	}
	wg.Wait()
}

func TestPrioritySchedulerChunksBulkAndPrioritizesWebSocket(t *testing.T) {
	pq := newPriorityScheduler()
	if err := pq.waitBulkChunk(t.Context()); err != nil {
		t.Fatalf("first waitBulkChunk: %v", err)
	}
	pq.noteInteractive()
	t0 := time.Now()
	if err := pq.waitBulkChunk(t.Context()); err != nil {
		t.Fatalf("yielded waitBulkChunk: %v", err)
	}
	if elapsed := time.Since(t0); elapsed < bulkYieldDelay/2 {
		t.Fatalf("expected waitBulkChunk to yield while interactive, elapsed=%v", elapsed)
	}

	bulkPayload := bytes.Repeat([]byte("0123456789abcdef"), (512*1024)/16)
	backend, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backend.Close()
	go func() {
		for {
			conn, err := backend.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 4096)
				n, err := c.Read(buf)
				if err != nil {
					return
				}
				if bytesContainsFold(buf[:n], websocketUpgradeHeader) {
					_, _ = c.Write(buf[:n])
					_, _ = io.Copy(c, c)
					return
				}
				_, _ = c.Write(bulkPayload)
			}(conn)
		}
	}()

	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := New(t.Context(), listener, func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", backend.Addr().String())
	})
	defer f.Close()

	bulkDone := make(chan error, 1)
	var gotBulk []byte
	go func() {
		c, err := net.Dial("tcp", f.Addr().String())
		if err != nil {
			bulkDone <- err
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := c.Write([]byte("GET /video.mp4 HTTP/1.1\r\nHost: x\r\n\r\n")); err != nil {
			bulkDone <- err
			return
		}
		gotBulk, err = io.ReadAll(c)
		bulkDone <- err
	}()

	wsConn, err := net.Dial("tcp", f.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer wsConn.Close()
	_ = wsConn.SetDeadline(time.Now().Add(5 * time.Second))
	wsReq := []byte("GET /ws HTTP/1.1\r\nHost: x\r\nUpgrade: WebSocket\r\nConnection: Upgrade\r\n\r\n")
	if _, err := wsConn.Write(wsReq); err != nil {
		t.Fatal(err)
	}
	gotWS := make([]byte, len(wsReq))
	if _, err := io.ReadFull(wsConn, gotWS); err != nil {
		t.Fatalf("ws read: %v", err)
	}
	if !bytes.Equal(gotWS, wsReq) {
		t.Fatalf("ws echo mismatch")
	}
	_ = wsConn.Close()

	if err := <-bulkDone; err != nil {
		t.Fatalf("bulk download: %v", err)
	}
	if !bytes.Equal(gotBulk, bulkPayload) {
		t.Fatalf("bulk mismatch: got %d bytes, want %d bytes", len(gotBulk), len(bulkPayload))
	}
}
