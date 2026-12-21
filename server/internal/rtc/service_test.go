package rtc

import (
	"bytes"
	"encoding/binary"
	"encoding/json/v2"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"t3lite.local/server/internal/assets"
	"t3lite.local/server/internal/auth"
)

type fixture struct {
	t       *testing.T
	s       *Service
	session *auth.IssuedSession
	dc      *webrtc.DataChannel
	token   string
	closed  chan struct{}
	inbox   chan webrtc.DataChannelMessage
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func setup(t *testing.T, scopes ...string) *fixture {
	t.Helper()
	base := t.TempDir()
	a, err := auth.New(auth.Config{BaseDir: base, EnvironmentID: "test"})
	must(t, err)
	t.Cleanup(func() { a.Close() })
	files, err := assets.New(assets.Config{BaseDir: base, Auth: a})
	must(t, err)
	s, err := New(t.Context(), a, files, "test", "", new(sync.RWMutex))
	must(t, err)
	t.Cleanup(s.Close)
	session, err := a.Issue(auth.IssueInput{Scopes: scopes})
	must(t, err)
	return &fixture{t: t, s: s, session: session, closed: make(chan struct{}), inbox: make(chan webrtc.DataChannelMessage, 128)}
}
func (f *fixture) post(body []byte, origin, typ, token string) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest("POST", "http://localhost/api/rtc/offer", bytes.NewReader(body))
	r.Header.Set("Content-Type", typ)
	r.Header.Set("Origin", origin)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, r)
	if w.Header().Get("Cache-Control") != "no-store" {
		f.t.Fatal("cacheable signaling")
	}
	return w
}
func TestOfferBoundary(t *testing.T) {
	f := setup(t)
	token := f.session.Token
	for _, tc := range []struct {
		origin, typ, token, body string
		want                     int
	}{
		{"http://localhost", "application/json", "", "{}", 401},
		{"", "application/json", token, "{}", 403},
		{"http://localhost.evil", "application/json", token, "{}", 403},
		{"http://localhost", "text/plain", token, "{}", 415},
		{"http://localhost", "application/json", token, strings.Repeat("x", 65537), 413},
		{"http://localhost", "application/json", token, `{"environmentId":"wrong","version":1}`, 400},
		{"http://localhost", "application/json", token, `{"environmentId":"test","version":1,"sdp":"bad"}`, 400},
	} {
		if got := f.post([]byte(tc.body), tc.origin, tc.typ, tc.token).Code; got != tc.want {
			t.Fatalf("got %d want %d", got, tc.want)
		}
	}
	denied, err := f.s.auth.Issue(auth.IssueInput{Scopes: []string{writeScope}})
	must(t, err)
	if f.post(nil, "http://localhost", "application/json", denied.Token).Code != 403 {
		t.Fatal("missing read scope accepted")
	}
	for _, addr := range []string{"turn:127.0.0.1:3478", "stun:user@host:3478", "stun:host:3478?foo", "stun:host", "host:65536", "192.168.1.1:0"} {
		if _, err := New(t.Context(), nil, nil, "test", addr, new(sync.RWMutex)); err == nil {
			t.Fatal("accepted invalid STUN or TURN")
		}
	}
	for _, addr := range []string{"stun:192.168.1.5:3478", "stun.example.invalid:3478", "203.0.113.5:3478", "[::1]:3478"} {
		s, err := New(t.Context(), nil, nil, "test", addr, new(sync.RWMutex))
		must(t, err)
		s.Close()
	}
}
func await(t *testing.T, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(8 * time.Second):
		t.Fatal("timeout")
	}
}
func (f *fixture) connect() {
	t := f.t
	t.Helper()
	pc, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	must(t, err)
	t.Cleanup(func() { pc.Close() })
	f.dc, err = pc.CreateDataChannel(label, nil)
	must(t, err)
	opened := make(chan struct{})
	f.dc.OnOpen(func() { close(opened) })
	f.dc.OnClose(func() { close(f.closed) })
	f.dc.OnMessage(func(msg webrtc.DataChannelMessage) {
		select {
		case f.inbox <- msg:
		case <-t.Context().Done():
		}
	})
	offer, err := pc.CreateOffer(nil)
	must(t, err)
	done := webrtc.GatheringCompletePromise(pc)
	must(t, pc.SetLocalDescription(offer))
	await(t, done)
	data, err := json.Marshal(offerRequest{Version: 1, Environment: "test", SDP: pc.LocalDescription().SDP})
	must(t, err)
	post := func(data []byte) *httptest.ResponseRecorder {
		return f.post(data, "http://localhost", "application/json", f.session.Token)
	}
	if post(bytes.Replace(data, []byte(`"version":1`), []byte(`"version":1,"version":1`), 1)).Code != 400 {
		t.Fatal("duplicate keys accepted")
	}
	if post(bytes.Replace(data, []byte(`"test"`), []byte(`"other"`), 1)).Code != 400 {
		t.Fatal("wrong environment accepted")
	}
	if post(bytes.ReplaceAll(data, []byte("typ host"), []byte("typ relay"))).Code != 400 {
		t.Fatal("relay accepted")
	}
	w := post(data)
	if w.Code != 200 {
		t.Fatalf("offer status %d", w.Code)
	}
	if post(data).Code != 409 {
		t.Fatal("offer replay accepted")
	}
	var answer struct {
		SDP   string `json:"sdp"`
		Token string `json:"token"`
	}
	must(t, json.Unmarshal(w.Body.Bytes(), &answer))
	f.token = answer.Token
	if len(f.token) < 20 || strings.Contains(answer.SDP, "typ relay") {
		t.Fatal("invalid answer")
	}
	must(t, pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer.SDP}))
	await(t, opened)
}
func (f *fixture) send(frame map[string]any) {
	f.t.Helper()
	b, err := json.Marshal(frame)
	must(f.t, err)
	must(f.t, f.dc.SendText(string(b)))
}
func (f *fixture) login() {
	f.t.Helper()
	f.send(map[string]any{"type": "auth", "version": 1, "environmentId": "test", "token": f.token})
}
func (f *fixture) ready() { f.t.Helper(); f.connect(); f.login(); f.expect("ready", 0) }
func (f *fixture) next() webrtc.DataChannelMessage {
	f.t.Helper()
	select {
	case m := <-f.inbox:
		return m
	case <-f.closed:
		f.t.Fatal("unexpected close")
	case <-time.After(5 * time.Second):
		f.t.Fatal("timeout waiting for frame")
	}
	return webrtc.DataChannelMessage{}
}
func (f *fixture) expect(typ string, id int) map[string]any {
	f.t.Helper()
	msg := f.next()
	var m map[string]any
	if !msg.IsString || json.Unmarshal(msg.Data, &m) != nil || m["type"] != typ || (id > 0 && m["id"] != float64(id)) {
		f.t.Fatalf("want %s:%d got %v:%v", typ, id, m["type"], m["id"])
	}
	return m
}
func (f *fixture) request(id int, method, path string, size int, headers map[string]string) {
	f.t.Helper()
	if headers == nil {
		headers = map[string]string{}
	}
	f.send(map[string]any{"type": "request", "id": id, "method": method, "path": path, "headers": headers, "size": size})
}
func (f *fixture) uploadURL(size int) (string, string) {
	f.t.Helper()
	u, err := f.s.assets.CreateUploadURL(assets.Object{"type": "file", "name": "notes.txt", "mimeType": "text/plain", "sizeBytes": size})
	must(f.t, err)
	return u["relativeUrl"].(string), u["attachmentId"].(string)
}
func (f *fixture) upload(id int, path string, size int, b []byte, status int) {
	f.t.Helper()
	f.request(id, "POST", path, size, map[string]string{"content-type": "text/plain"})
	f.expect("continue", id)
	for len(b) > 0 {
		n := min(chunk, len(b))
		frame := make([]byte, 4+n)
		binary.BigEndian.PutUint32(frame, uint32(id))
		copy(frame[4:], b[:n])
		must(f.t, f.dc.Send(frame))
		b = b[n:]
		if f.expect("ack", id)["bytes"] != float64(n) {
			f.t.Fatal("invalid credit")
		}
	}
	f.send(map[string]any{"type": "end", "id": id})
	if f.expect("response", id)["status"] != float64(status) {
		f.t.Fatalf("want upload status %d", status)
	}
	f.expect("end", id)
}
func TestPionDirect(t *testing.T) {
	f := setup(t)
	f.ready()
	data := bytes.Repeat([]byte("abcdef"), 50000)
	path, id := f.uploadURL(len(data))
	f.upload(1, path, len(data), data[:1], 400)
	f.upload(2, path, len(data), data, 204)
	f.upload(3, path, len(data), data, 204)
	f.upload(4, path, len(data), bytes.Repeat([]byte("X"), 100), 400)
	conflict := bytes.Clone(data)
	conflict[0] = '!'
	f.upload(5, path, len(data), conflict, 409)
	link, err := f.s.assets.CreateURL(t.Context(), assets.Object{"_tag": "attachment", "attachmentId": id, "fileName": "notes.txt"})
	must(t, err)
	get := link["relativeUrl"].(string)
	f.s.drain.Lock()
	f.request(90, "POST", path, len(data), nil)
	flag := f.expect("error", 90)["code"]
	f.s.drain.Unlock()
	if flag != "busy" {
		t.Fatal("admitted upload while draining")
	}
	f.request(6, "GET", get, 0, nil)
	if f.expect("response", 6)["status"] != float64(200) {
		t.Fatal("asset read failed")
	}
	var received []byte
	read := func(id uint32) []byte {
		t.Helper()
		msg := f.next()
		if msg.IsString || len(msg.Data) > chunk+4 || binary.BigEndian.Uint32(msg.Data) != id {
			t.Fatal("wrong binary frame")
		}
		return msg.Data[4:]
	}
	for len(received) < window {
		received = append(received, read(6)...)
	}
	// No credit left on 6. A concurrent range must complete before it can resume.
	f.request(7, "GET", get+"?v=1", 0, map[string]string{"range": "bytes=10-19"})
	resp := f.expect("response", 7)
	if resp["status"] != float64(206) || resp["headers"].(map[string]any)["content-range"] != "bytes 10-19/300000" || !bytes.Equal(read(7), data[10:20]) {
		t.Fatal("range failed")
	}
	f.expect("end", 7)
	f.send(map[string]any{"type": "ack", "id": 6, "bytes": window})
	for len(received) < len(data) {
		received = append(received, read(6)...)
	}
	f.expect("end", 6)
	if !bytes.Equal(data, received) {
		t.Fatal("wrong asset")
	}
	f.request(8, "GET", "https://example.invalid/api/assets/x.y/z", 0, nil)
	f.expect("error", 8)
	f.request(9, "GET", get, 0, map[string]string{"authorization": "bad"})
	f.expect("error", 9)
	f.request(10, "POST", "/api/attachments/upload/a.b", 1, nil)
	if f.expect("response", 10)["status"] != float64(404) {
		t.Fatal("unsigned write")
	}
	_ = read(10)
	f.expect("end", 10)
	pending, newID := f.uploadURL(3)
	f.request(11, "POST", pending, 3, nil)
	f.expect("continue", 11)
	must(t, f.dc.Send([]byte{0, 0, 0, 11, 1, 2, 3}))
	f.expect("ack", 11)
	_, err = f.s.auth.Revoke(f.session.SessionID)
	must(t, err)
	await(t, f.closed)
	f.s.Close()
	if _, err = f.s.assets.AttachmentPath(newID); err == nil {
		t.Fatal("revoked upload committed")
	}
}
func TestPionAuthorization(t *testing.T) {
	t.Run("read-only", func(t *testing.T) {
		f := setup(t, readScope)
		f.ready()
		path, _ := f.uploadURL(1)
		f.request(1, "POST", path, 1, nil)
		if f.expect("error", 1)["code"] != "forbidden" {
			t.Fatal("missing write scope")
		}
		f.login()
		await(t, f.closed)
	})
	t.Run("before-auth", func(t *testing.T) {
		f := setup(t)
		f.connect()
		f.request(1, "GET", "/api/assets/a.b/c", 0, nil)
		await(t, f.closed)
	})
	t.Run("wrong-token", func(t *testing.T) { f := setup(t); f.connect(); f.token = "wrong"; f.login(); await(t, f.closed) })
	t.Run("limits-cancel-disconnect", func(t *testing.T) {
		f := setup(t)
		f.ready()
		path, id := f.uploadURL(1)
		for i := 1; i <= 4; i++ {
			f.request(i, "POST", path, 1, nil)
			f.expect("continue", i)
		}
		f.request(5, "POST", path, 1, nil)
		if f.expect("error", 5)["code"] != "busy" {
			t.Fatal("exceeded concurrency limit")
		}
		f.send(map[string]any{"type": "cancel", "id": 1})
		must(t, f.dc.Close())
		await(t, f.closed)
		f.s.Close()
		if _, err := f.s.assets.AttachmentPath(id); err == nil {
			t.Fatal("disconnected upload committed")
		}
	})
}

func TestRequestBoundary(t *testing.T) {
	p := &peer{ctx: t.Context()}
	zero := int64(0)
	for _, path := range []string{"/api/auth/session", "//host/api/assets/a.b/c", "/api/assets/a.b/a%2fb", "/api/assets/a.b/../x", "/api/assets/a.b/%2e%2e", "/api/assets/a.b/c#fragment", "/api/assets/no-signature/x", "/api/attachments/upload/a.b"} {
		if st, ok := p.newStream(request{Method: "GET", Path: path, Size: &zero}); ok {
			st.cancel()
			t.Fatal("invalid path admitted")
		}
	}
	size := int64(50<<20) + 1
	if st, ok := p.newStream(request{Method: "POST", Path: "/api/attachments/upload/a.b", Size: &size}); ok {
		st.cancel()
		t.Fatal("oversize upload admitted")
	}
	size = window + 1
	st, ok := p.newStream(request{Method: "POST", Path: "/api/attachments/upload/a.b", Size: &size})
	if !ok {
		t.Fatal("valid request rejected")
	}
	defer st.cancel()
	if st.receive([]byte{1}) {
		t.Fatal("received upload before continue")
	}
	st.started = true
	for i := 0; i < window/chunk; i++ {
		if !st.receive(make([]byte, chunk)) {
			t.Fatal("window too small")
		}
	}
	if st.receive([]byte{1}) || st.ack(1) {
		t.Fatal("invalid flow control accepted")
	}
}
