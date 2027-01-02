package host

import (
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/clientlogs"
	"t3lite.local/server/internal/connview"
	"t3lite.local/server/internal/disabled"
	"t3lite.local/server/internal/orchestration"
	"t3lite.local/server/internal/rtc"
	"t3lite.local/server/internal/store"
	"t3lite.local/server/internal/terminal"
)

type requestState struct {
	cancel context.CancelFunc
	ack    chan struct{}
}
type socket struct {
	diagnostics *clientlogs.Client
	server      *Server
	debug       *transportDebug
	entry       *connview.Entry
	conn        rtc.RPCStream
	reject      func(websocket.StatusCode, string)
	ctx         context.Context
	session     *auth.Session
	mu          sync.Mutex
	writes      socketWrites
	requests    map[string]*requestState
	wg          sync.WaitGroup
}

func (s *Server) webSocket(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("orchestrationProtocol") != "2" {
		jsonResponse(w, 426, Object{"code": "orchestration_protocol_incompatible", "message": "This server requires orchestration protocol 2.", "orchestrationProtocolVersion": 2})
		return
	}
	// Authentication consumes a single-use ticket, unlike the passive socket.
	if !s.drain.TryRLock() {
		http.Error(w, errDraining.Error(), http.StatusServiceUnavailable)
		return
	}
	session, err := s.Auth.AuthenticateWebSocket(r)
	s.drain.RUnlock()
	if err != nil {
		auth.WriteError(w, err)
		return
	}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionContextTakeover})
	if err != nil {
		return
	}
	conn.SetReadLimit(rtc.MaxRPCMessage)
	s.serveSocket(s.ctx, webSocketRoute(r.Context()), session, websocketStream{conn}, func(code websocket.StatusCode, reason string) { _ = conn.Close(code, reason) })
}

type websocketStream struct{ *websocket.Conn }

func (w websocketStream) ReadMessage(ctx context.Context) ([]byte, error) {
	_, data, err := w.Read(ctx)
	return data, err
}
func (w websocketStream) WriteMessage(ctx context.Context, data []byte) error {
	return w.Write(ctx, websocket.MessageText, data)
}
func (w websocketStream) Ready() error { return nil }

func (s *Server) tailcatRPC(ctx context.Context, session *auth.Session, conn rtc.RPCStream) {
	if !s.drain.TryRLock() {
		return
	}
	allowed := rtc.WebOwner(s.Auth, session)
	s.drain.RUnlock()
	if !allowed {
		return
	}
	s.serveSocket(ctx, rpcRoute{transport: "rtc_rpc_8890"}, session, conn, func(websocket.StatusCode, string) { _ = conn.CloseNow() })
}

func (s *Server) serveSocket(parent context.Context, route rpcRoute, session *auth.Session, conn rtc.RPCStream, reject func(websocket.StatusCode, string)) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	defer conn.CloseNow()
	c := &socket{server: s, conn: conn, reject: reject, ctx: ctx, session: session, requests: map[string]*requestState{}}
	c.diagnostics = clientlogs.Bind(ctx, func() bool { return s.guardPayload(session, clientlogs.Method, nil) == nil })
	defer s.clientLogs.Drop(c.diagnostics)
	release := s.Auth.TrackConnection(session.SessionID, func() { cancel(); _ = conn.CloseNow() })
	defer release()
	if ctx.Err() != nil || s.Auth.CheckSession(session) != nil || conn.Ready() != nil {
		return
	}
	c.entry = connview.Track(route.transport, route.pathSampler(conn))
	defer c.entry.Close()
	if c.debug = startTransportDebug(route); c.debug != nil {
		defer c.debug.emit("disconnect")
		c.wg.Add(1)
		go func() { defer c.wg.Done(); c.debug.run(ctx) }()
	}
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := s.Auth.CheckSession(session); err != nil {
					cancel()
					reject(websocket.StatusPolicyViolation, "Session is no longer valid")
					return
				}
				if c.write(Object{"_tag": "Pong"}) != nil {
					return
				}
			}
		}
	}()
	for {
		raw, err := conn.ReadMessage(ctx)
		if err != nil {
			break
		}
		c.entry.AddRead(len(raw))
		if c.debug != nil {
			c.debug.read.Add(int64(len(raw)))
		}
		if err = c.receive(raw); err != nil {
			reject(websocket.StatusInvalidFramePayloadData, "Invalid RPC envelope")
			break
		}
	}
	cancel()
	c.mu.Lock()
	for _, pending := range c.requests {
		pending.cancel()
	}
	c.mu.Unlock()
	c.wg.Wait()
}

// Hand off ownership only at frame boundaries. Keep FIFO order in each queue
// and never hold mu during transport I/O.
type socketWrites struct {
	mu                sync.Mutex
	busy              bool
	receipts, regular []chan struct{}
}

func (w *socketWrites) lock(receipt bool) {
	w.mu.Lock()
	if !w.busy {
		w.busy = true
		w.mu.Unlock()
		return
	}
	ready := make(chan struct{})
	if receipt {
		w.receipts = append(w.receipts, ready)
	} else {
		w.regular = append(w.regular, ready)
	}
	w.mu.Unlock()
	<-ready
}

func (w *socketWrites) unlock() {
	w.mu.Lock()
	defer w.mu.Unlock()
	queue := &w.receipts
	if len(*queue) == 0 {
		queue = &w.regular
	}
	if len(*queue) == 0 {
		w.busy = false
		return
	}
	next := (*queue)[0]
	(*queue)[0] = nil
	*queue = (*queue)[1:]
	close(next)
}

func (c *socket) write(value any) error {
	return c.writeFrame(value, false)
}

func (c *socket) writeFrame(value any, receipt bool) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	c.writes.lock(receipt)
	defer c.writes.unlock()
	ctx, cancel := context.WithTimeout(c.ctx, 30*time.Second)
	defer cancel()
	err = c.conn.WriteMessage(ctx, raw)
	if err == nil {
		if c.entry != nil {
			c.entry.AddWritten(len(raw))
		}
		if c.debug != nil {
			c.debug.written.Add(int64(len(raw)))
		}
	}
	return err
}
func (c *socket) receive(raw []byte) error {
	var envelope any
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return err
	}
	// encoding/json silently merges duplicate keys. Reject ambiguous diagnostic
	// envelopes before any member of a batch can take effect.
	if batch, ok := envelope.([]any); ok {
		for _, v := range batch {
			if orchestration.Obj(v)["tag"] == clientlogs.Method {
				if !jsontext.Value(raw).IsValid() {
					return errors.New("invalid diagnostics envelope")
				}
				break
			}
		}
		for _, v := range batch {
			if err := c.frame(orchestration.Obj(v)); err != nil {
				return err
			}
		}
		return nil
	}
	if orchestration.Obj(envelope)["tag"] == clientlogs.Method && !jsontext.Value(raw).IsValid() {
		return errors.New("invalid diagnostics envelope")
	}
	return c.frame(orchestration.Obj(envelope))
}
func requestKey(id any) string { return fmt.Sprintf("%T:%v", id, id) }
func (c *socket) frame(frame Object) error {
	if err := c.ctx.Err(); err != nil {
		return err
	}
	switch orchestration.Text(frame["_tag"]) {
	case "Ping":
		return c.write(Object{"_tag": "Pong"})
	case "Pong":
		return nil
	case "Eof":
		return nil
	case "Ack":
		key := requestKey(frame["requestId"])
		c.mu.Lock()
		p := c.requests[key]
		c.mu.Unlock()
		if p != nil {
			select {
			case p.ack <- struct{}{}:
			default:
			}
		}
		return nil
	case "Interrupt":
		key := requestKey(frame["requestId"])
		c.mu.Lock()
		p := c.requests[key]
		c.mu.Unlock()
		if p != nil {
			p.cancel()
		}
		return nil
	case "Request":
		id, ok := frame["id"]
		if !ok {
			return errors.New("request id is required")
		}
		key := requestKey(id)
		method := orchestration.Text(frame["tag"])
		if method == "" {
			return errors.New("RPC tag is required")
		}
		ctx, cancel := context.WithCancel(c.ctx)
		state := &requestState{cancel: cancel, ack: make(chan struct{}, 1)}
		c.mu.Lock()
		if _, exists := c.requests[key]; exists {
			c.mu.Unlock()
			cancel()
			return errors.New("duplicate active request id")
		}
		c.requests[key] = state
		c.mu.Unlock()
		c.wg.Add(1)
		go func() {
			defer c.wg.Done()
			defer cancel()
			defer func() { c.mu.Lock(); delete(c.requests, key); c.mu.Unlock() }()
			c.handle(ctx, state, id, method, frame["payload"], frame["discard"] == true, frame["isNotification"] == true)
		}()
		return nil
	default:
		return errors.New("unknown RPC frame")
	}
}
func (c *socket) handle(ctx context.Context, state *requestState, id any, method string, rawPayload any, discard, notification bool) {
	p := orchestration.Obj(rawPayload)
	messageDispatch := method == "orchestration.dispatchCommand" && p["type"] == "message.dispatch"
	acknowledged := false
	finish := func(value any, err error) {
		if notification || (discard && acknowledged) {
			return
		}
		if err != nil {
			var defect interface{ RPCDefect() map[string]any }
			if errors.As(err, &defect) {
				_ = c.write(Object{"_tag": "Exit", "requestId": id, "exit": Object{"_tag": "Failure", "cause": []any{Object{"_tag": "Die", "defect": defect.RPCDefect()}}}})
				return
			}
			wire := c.server.rpcError(method, p, err)
			var unsupported *UnsupportedRPCError
			if errors.As(err, &unsupported) || wire == nil {
				_ = c.write(Object{"_tag": "Exit", "requestId": id, "exit": Object{"_tag": "Failure", "cause": []any{Object{"_tag": "Die", "defect": err.Error()}}}})
				return
			}
			_ = c.write(Object{"_tag": "Exit", "requestId": id, "exit": Object{"_tag": "Failure", "cause": []any{Object{"_tag": "Fail", "error": wire}}}})
		} else {
			_ = c.writeFrame(Object{"_tag": "Exit", "requestId": id, "exit": Object{"_tag": "Success", "value": value}}, messageDispatch)
		}
	}
	if ctx.Err() != nil {
		return
	}
	if err := c.server.Auth.CheckSession(c.session); err != nil {
		c.reject(websocket.StatusPolicyViolation, "Session is no longer valid")
		return
	}
	if method == "diagnostics.uploadSendLog" {
		if err := c.server.Auth.CheckSession(c.session, "orchestration:read"); err != nil {
			finish(nil, err)
			return
		}
		if discard || notification {
			finish(Object{"ok": false}, nil)
			return
		}
		raw, _ := p["text"].(string)
		if len(raw) > maxSendLogUploadBytes {
			finish(nil, errors.New("send log exceeds 2 MB limit"))
			return
		}
		live, _ := p["live"].(bool)
		res, status, _, msg := c.server.saveSendLogPayload([]byte(raw), live)
		if status != http.StatusOK {
			finish(nil, errors.New(msg))
			return
		}
		finish(res, nil)
		return
	}
	if method == "orchestration.readThreadBoard" {
		if err := c.server.Auth.CheckSession(c.session, "orchestration:read"); err != nil {
			finish(nil, err)
			return
		}
		if discard || notification {
			finish(Object{"threadId": "", "messages": []any{}}, nil)
			return
		}
		threadID := strings.TrimSpace(orchestration.Text(p["threadId"]))
		var afterSeq int64
		if raw, ok := p["afterSeq"].(float64); ok && raw >= 0 {
			afterSeq = int64(raw)
		}
		limit := 50
		if raw, ok := p["limit"].(float64); ok && raw > 0 {
			limit = int(raw)
		}
		msgs, err := c.server.Store.ListBoardMessages(ctx, threadID, afterSeq, limit)
		if err != nil {
			finish(nil, err)
			return
		}
		finish(Object{"threadId": threadID, "messages": msgs}, nil)
		return
	}
	_, known := c.server.Config.RPCScopes[method]
	if !known {
		if !notification {
			_ = c.write(Object{"_tag": "Exit", "requestId": id, "exit": Object{"_tag": "Failure", "cause": []any{Object{"_tag": "Die", "defect": "Unknown request tag: " + method}}}})
		}
		return
	}
	if err := c.server.Validation.Validate(method, rawPayload); err != nil {
		if method == clientlogs.Method {
			finish(clientlogs.Result{Status: "denied"}, nil)
			return
		}
		if !notification {
			_ = c.write(Object{"_tag": "Exit", "requestId": id, "exit": Object{"_tag": "Failure", "cause": []any{Object{"_tag": "Die", "defect": err.Error()}}}})
		}
		return
	}
	if err := c.server.guardPayload(c.session, method, p); err != nil {
		finish(nil, err)
		return
	}
	// Reject before acknowledging discard. Passive streams don't own the
	// gate for their lifetime; terminal.attach gates PTY setup separately.
	if !c.server.drain.TryRLock() {
		finish(nil, errDraining)
		return
	}
	if method == clientlogs.Method {
		// This passive wait must not block supervisor drain. No fire-and-forget grants.
		c.server.drain.RUnlock()
		if !discard && !notification {
			finish(c.server.clientLogs.Handle(ctx, c.diagnostics, p), nil)
		} else {
			finish(clientlogs.Result{Status: "denied"}, nil)
		}
		return
	}
	var releaseSetup func()
	switch {
	case !c.server.Config.RPCStreams[method], method == "git.runStackedAction", method == "server.updateServerWithProgress":
		defer c.server.drain.RUnlock()
	case method == "terminal.attach", method == "subscribeServerConfig", strings.HasPrefix(method, "provider."):
		releaseSetup = sync.OnceFunc(c.server.drain.RUnlock)
		defer releaseSetup()
	default:
		c.server.drain.RUnlock()
	}
	if discard && !notification {
		_ = c.write(Object{"_tag": "Exit", "requestId": id, "exit": Object{"_tag": "Success", "value": nil}})
		acknowledged = true
	}
	if c.server.Config.RPCStreams[method] {
		sendBatch := func(values []any) error {
			if releaseSetup != nil {
				releaseSetup()
			}
			if notification || discard || len(values) == 0 {
				return nil
			}
			if err := c.server.Auth.CheckSession(c.session, c.server.requiredScopes(method, p)...); err != nil {
				return err
			}
			highPriority := method == "orchestrationV2.subscribeShell" || method == "subscribeServerConfig"
			if err := c.writeFrame(Object{"_tag": "Chunk", "requestId": id, "values": values}, highPriority); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-state.ack:
				return nil
			}
		}
		send := func(v any) error {
			return sendBatch([]any{v})
		}
		err := c.server.streamBatch(auth.WithSession(ctx, c.session), method, p, c.session, send, sendBatch)
		if errors.Is(err, context.Canceled) {
			finish(nil, nil)
		} else {
			finish(nil, err)
		}
		return
	}
	traceMessage := c.debug != nil && messageDispatch
	if traceMessage {
		c.debug.dispatch()
	}
	value, err := c.server.unary(auth.WithSession(ctx, c.session), method, p)
	if traceMessage && err == nil {
		// A durable receipt (including deduplication), not proof of client receipt or execution.
		c.debug.receipt()
	}
	finish(value, err)
}
func (s *Server) rpcError(method string, p Object, err error) Object {
	var ae *auth.Error
	if errors.As(err, &ae) {
		return Object{"_tag": "EnvironmentAuthorizationError", "message": err.Error(), "requiredScope": ae.RequiredScope, "requiredPermission": ae.RequiredPermission}
	}
	if method == "server.getDatabaseStorage" || method == "attachments.delete" || method == "subscribeTerminalMetadata" {
		return nil
	}
	if w, ok := err.(interface{ Wire() map[string]any }); ok {
		wire := w.Wire()
		if wire["_tag"] == "ServerSettingsError" && !validSettingsErrorOperation(wire["operation"]) {
			copy := Object{}
			for key, value := range wire {
				copy[key] = value
			}
			copy["operation"] = settingsErrorOperation(method)
			return copy
		}
		return wire
	}
	switch method {
	case "orchestration.launchThread":
		return Object{"_tag": "OrchestrationV2ThreadLaunchError", "commandId": p["commandId"], "projectId": p["projectId"], "message": err.Error()}
	case "orchestration.getTurnDiff":
		return Object{"_tag": "OrchestrationGetTurnDiffError", "message": err.Error()}
	case "orchestration.getFullThreadDiff":
		return Object{"_tag": "OrchestrationGetFullThreadDiffError", "message": err.Error()}
	case "orchestration.searchThread", "orchestration.searchThreadStream":
		return Object{"_tag": "OrchestrationV2SearchThreadError", "cause": Object{"name": "Error", "message": err.Error()}}
	case "orchestration.searchThreads":
		return Object{"_tag": "OrchestrationSearchThreadsError", "message": err.Error()}
	case "orchestration.dispatchCommand":
		return Object{"_tag": "OrchestrationV2DispatchCommandError", "commandId": p["commandId"], "commandType": p["type"], "message": err.Error()}
	case "projects.mutate":
		return Object{"_tag": "ProjectMutationError", "commandId": p["commandId"], "message": err.Error()}
	case "orchestration.getThreadProjection", "orchestration.getTurnItem", "orchestration.subscribeThread":
		return Object{"_tag": "OrchestrationV2GetThreadProjectionError", "threadId": p["threadId"], "message": err.Error()}
	case "orchestration.getArchivedShellSnapshot", "orchestration.getThreadFamily", "orchestration.getWorktreeThreadIds", "orchestration.getOlderSettledThreads", "orchestration.getThreadLinkMetadata", "orchestration.getThreadTitles", "orchestration.subscribeShell":
		return Object{"_tag": "OrchestrationV2GetShellSnapshotError", "message": err.Error()}
	case "subscribeAuthAccess":
		return Object{"_tag": "AuthAccessStreamError", "message": err.Error()}
	case "server.updateSettings", "server.renameThreadLabel", "server.getSettings", "server.getConfig", "subscribeServerConfig", "server.runStorageCleanup":
		return Object{"_tag": "ServerSettingsError", "settingsPath": s.Config.BaseDir + "/userdata/settings.json", "operation": settingsErrorOperation(method), "cause": Object{"name": "Error", "message": err.Error()}}
	default:
		return nil
	}
}
func (s *Server) stream(ctx context.Context, method string, p Object, session *auth.Session, send func(any) error) error {
	if method == "git.runStackedAction" {
		_, err := s.Workspace.Dispatch(ctx, method, p)
		return err
	}
	if strings.HasPrefix(method, "peerLinks.") {
		return s.Peer.Subscribe(ctx, method, p, func(value map[string]any) error { return send(value) })
	}
	if handled, err := s.retainedStream(ctx, method, p, send); handled {
		return err
	}
	if handled, err := s.Workbench.Subscribe(ctx, method, p, send); handled {
		return err
	}
	if method == "orchestration.searchThreadStream" {
		value, err := s.Engine.Find(ctx, p)
		if err != nil {
			return err
		}
		return send(value)
	}
	if method == "subscribeServerConfig" {
		wake, unsubscribe := s.Settings.Subscribe()
		defer unsubscribe()
		statusWake, unsubscribeStatus := s.Providers.SubscribeProviderStatus()
		defer unsubscribeStatus()
		keys, unsubscribeKeys := s.System.SubscribeKeybindings()
		defer unsubscribeKeys()
		var pluginWake <-chan struct{}
		if s.Plugins != nil {
			var unsubscribePlugins func()
			pluginWake, unsubscribePlugins = s.Plugins.Subscribe()
			defer unsubscribePlugins()
		}
		var skillWake <-chan struct{}
		if s.Skills != nil {
			var unsubscribeSkills func()
			skillWake, unsubscribeSkills = s.Skills.Subscribe()
			defer unsubscribeSkills()
		}
		config, err := s.serverConfig(ctx)
		if err != nil {
			return err
		}
		if err = send(Object{"version": 1, "type": "snapshot", "config": config}); err != nil {
			return err
		}
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-keys:
				if err = send(Object{"version": 1, "type": "keybindingsUpdated", "payload": s.System.Keybindings()}); err != nil {
					return err
				}
				continue
			case <-pluginWake:
				if !s.drain.TryRLock() {
					return errDraining
				}
				nextConfig, e := s.serverConfig(ctx)
				s.drain.RUnlock()
				if e != nil {
					return e
				}
				if err = send(Object{"version": 1, "type": "snapshot", "config": nextConfig}); err != nil {
					return err
				}
				continue
			case <-skillWake:
				if !s.drain.TryRLock() {
					return errDraining
				}
				nextConfig, e := s.serverConfig(ctx)
				s.drain.RUnlock()
				if e != nil {
					return e
				}
				if err = send(Object{"version": 1, "type": "snapshot", "config": nextConfig}); err != nil {
					return err
				}
				continue
			case <-wake:
				if err = send(Object{"version": 1, "type": "settingsUpdated", "payload": Object{"settings": s.Settings.Public()}}); err != nil {
					return err
				}
			case <-statusWake:
				// Auth verification finished without changing settings.
			}
			if !s.drain.TryRLock() {
				return errDraining
			}
			providers, e := s.Providers.Snapshot(usageContext(ctx), s.providerInstances())
			s.drain.RUnlock()
			if e != nil {
				return e
			}
			if err = send(Object{"version": 1, "type": "providerStatuses", "payload": Object{"providers": providers}}); err != nil {
				return err
			}
		}
	}
	if events, handled, err := s.Providers.Subscribe(ctx, method, p); handled {
		if err != nil {
			return err
		}
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case event, ok := <-events:
				if !ok {
					return nil
				}
				if err = send(event); err != nil {
					return err
				}
			}
		}
	}
	if events, handled, err := s.System.Subscribe(ctx, method, p); handled {
		if err != nil {
			return err
		}
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case event, ok := <-events:
				if !ok {
					return nil
				}
				if err = send(event); err != nil {
					return err
				}
			}
		}
	}
	if method == "terminal.attach" || method == "terminal.observe" || method == "subscribeTerminalMetadata" {
		events, err := s.Terminal.Subscribe(ctx, method, p)
		if err != nil {
			return err
		}
		for {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case event, ok := <-events:
				if !ok {
					return nil
				}
				if err = send(event); err != nil {
					return err
				}
			}
		}
	}
	if method == "filesystem.watchDirectory" {
		return s.Workspace.WatchDirectory(ctx, p, send)
	}
	if method == "subscribePanelEvents" {
		return s.subscribePanelEvents(ctx, p, send)
	}
	if method == "orchestration.subscribeShell" || method == "orchestration.subscribeThread" {
		return s.orchestrationStream(ctx, method, p, send)
	}
	if method == "subscribeAuthAccess" {
		wake, unsubscribe := s.Auth.SubscribeChanges()
		defer unsubscribe()
		var revision uint64
		for {
			snapshot, err := s.Auth.AccessSnapshot(session.SessionID)
			if err != nil {
				return err
			}
			revision++
			if err = send(Object{"version": 1, "revision": revision, "type": "snapshot", "payload": snapshot}); err != nil {
				return err
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case _, ok := <-wake:
				if !ok {
					return nil
				}
			}
		}
	}
	if initial, handled, err := disabled.Stream(method, p); handled {
		if err != nil {
			return err
		}
		for _, v := range initial {
			if err = send(v); err != nil {
				return err
			}
		}
		<-ctx.Done()
		return ctx.Err()
	}
	_ = terminal.Methods
	return &UnsupportedRPCError{Method: method}
}

const (
	maxThreadResumeEvents   = 128
	maxThreadResumeBytes    = 1_048_576
	maxThreadLiveBatchBytes = maxThreadResumeBytes
)

func batchFromSingle(send func(any) error) func([]any) error {
	return func(values []any) error {
		for _, v := range values {
			if err := send(v); err != nil {
				return err
			}
		}
		return nil
	}
}

func (s *Server) streamBatch(ctx context.Context, method string, p Object, session *auth.Session, send func(any) error, sendBatch func([]any) error) error {
	if method == "orchestration.subscribeShell" || method == "orchestration.subscribeThread" {
		return s.orchestrationStreamBatch(ctx, method, p, send, sendBatch)
	}
	return s.stream(ctx, method, p, session, send)
}

func (s *Server) orchestrationStream(ctx context.Context, method string, p Object, send func(any) error) error {
	return s.orchestrationStreamBatch(ctx, method, p, send, batchFromSingle(send))
}

func (s *Server) orchestrationStreamBatch(ctx context.Context, method string, p Object, send func(any) error, sendBatch func([]any) error) error {
	if method == "orchestration.subscribeThread" {
		return s.subscribeThreadStream(ctx, p, sendBatch)
	}
	return s.subscribeShellStream(ctx, p, send)
}

func parseNonNegativeSeq(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if n >= 0 {
			return int64(n), true
		}
	case int64:
		if n >= 0 {
			return n, true
		}
	case int:
		if n >= 0 {
			return int64(n), true
		}
	}
	return 0, false
}

func encodedItemsBytes(items []orchestration.Object, limit int64) (int64, error) {
	var total int64
	for _, item := range items {
		raw, err := json.Marshal(item)
		if err != nil {
			return 0, err
		}
		total += int64(len(raw))
		if total > limit {
			return total, nil
		}
	}
	return total, nil
}

func (s *Server) loadThreadInitialBatch(
	ctx context.Context,
	threadID string,
	hasAfter bool,
	cursor int64,
	acceptBounded bool,
	opts orchestration.BoundedThreadOptions,
) ([]orchestration.Object, int64, error) {
	if hasAfter {
		var replayed bool
		var replayItems []orchestration.Object
		var nextCursor int64
		err := s.Store.View(ctx, func(tx *store.Tx) error {
			var deleted bool
			if rec, err := tx.Get("thread_shell", threadID); err == nil {
				deleted = rec["deletedAt"] != nil
			} else if errors.Is(err, store.ErrNotFound) {
				p, tErr := tx.Get("thread", threadID)
				if tErr != nil {
					if errors.Is(tErr, store.ErrNotFound) {
						return nil
					}
					return tErr
				}
				deleted = orchestration.Obj(p["thread"])["deletedAt"] != nil
			} else {
				return err
			}
			highWater := tx.Sequence()
			if cursor > highWater {
				return nil
			}
			if cursor == highWater {
				if deleted {
					return nil
				}
				replayItems = []orchestration.Object{}
				nextCursor = highWater
				replayed = true
				return nil
			}
			if deleted {
				events, err := tx.ThreadDeletion(threadID, cursor)
				if err != nil || len(events) == 0 {
					return err
				}
				replayItems, _ = orchestration.CoalesceThreadReplayEvents(events)
				nextCursor = highWater
				replayed = true
				return nil
			}
			ok, err := tx.ThreadReplayStats(threadID, cursor, maxThreadResumeEvents, maxThreadResumeBytes)
			if err != nil || !ok {
				return err
			}
			events, err := tx.ThreadEvents(threadID, cursor, maxThreadResumeEvents+1)
			if err != nil || len(events) > maxThreadResumeEvents {
				return err
			}
			coalesced, hasCreate := orchestration.CoalesceThreadReplayEvents(events)
			if hasCreate {
				return nil
			}
			if len(coalesced) > maxThreadResumeEvents {
				return nil
			}
			// Apply the requested window after coalescing; a deleted thread has no fallback snapshot.
			limit := int64(maxThreadResumeBytes)
			if acceptBounded {
				limit = min(limit, int64(opts.PagePolicy().MaxEncodedBytes))
			}
			nBytes, err := encodedItemsBytes(coalesced, limit)
			if err != nil || nBytes > limit {
				return err
			}
			replayItems = coalesced
			nextCursor = highWater
			replayed = true
			return nil
		})
		if err != nil {
			return nil, 0, err
		}
		if replayed {
			return replayItems, nextCursor, nil
		}
	}
	snapshot, seq, err := s.Engine.GetThreadStreamSnapshot(ctx, threadID, acceptBounded, opts)
	if err != nil {
		return nil, 0, err
	}
	return []orchestration.Object{snapshot}, seq, nil
}

func sendCoalescedBatches(items []orchestration.Object, maxBytes int64, sendBatch func([]any) error) error {
	if len(items) == 0 {
		return nil
	}
	batch := make([]any, 0, len(items))
	var batchBytes int64
	for _, item := range items {
		raw, err := json.Marshal(item)
		if err != nil {
			return err
		}
		itemBytes := int64(len(raw))
		if len(batch) > 0 && batchBytes+itemBytes > maxBytes {
			if err := sendBatch(batch); err != nil {
				return err
			}
			batch = make([]any, 0, len(items))
			batchBytes = 0
		}
		batch = append(batch, item)
		batchBytes += itemBytes
	}
	if len(batch) > 0 {
		return sendBatch(batch)
	}
	return nil
}

func (s *Server) subscribeThreadStream(ctx context.Context, p Object, sendBatch func([]any) error) error {
	threadID := orchestration.Text(p["threadId"])
	wake, unsubscribe := s.Store.SubscribeThread(threadID)
	defer unsubscribe()
	cursor, hasAfter := parseNonNegativeSeq(p["afterSequence"])
	acceptBounded := p["acceptBoundedSnapshot"] == true
	initialMaxUserTurns, _ := parseNonNegativeSeq(p["initialMaxUserTurns"])
	initialMaxBytes, _ := parseNonNegativeSeq(p["initialMaxBytes"])
	opts := orchestration.BoundedThreadOptions{
		DeferWork:        p["acceptDeferredWork"] == true,
		CompactTurnItems: p["acceptCompactTurnItems"] == true,
		DedupeBodies:     p["acceptDedupedBodies"] == true,
		CompactIds:       p["acceptCompactIds"] == true,
		MaxUserTurns:     int(initialMaxUserTurns),
		MaxEncodedBytes:  int(initialMaxBytes),
	}

	initialItems, cursor, err := s.loadThreadInitialBatch(ctx, threadID, hasAfter, cursor, acceptBounded, opts)
	if err != nil {
		return err
	}
	wantSync := p["requestCompletionMarker"] == true
	initialBatch := make([]any, 0, len(initialItems)+1)
	for _, item := range initialItems {
		initialBatch = append(initialBatch, item)
	}
	if wantSync {
		initialBatch = append(initialBatch, Object{"kind": "synchronized"})
	}
	if len(initialBatch) > 0 {
		if err := sendBatch(initialBatch); err != nil {
			return err
		}
	}

	for {
		// ACK backpressure can outlast retention. Never advance over a pruned gap.
		var events []store.Event
		var retained bool
		var head int64
		err := s.Store.View(ctx, func(tx *store.Tx) error {
			head = tx.Sequence()
			var err error
			retained, err = tx.RetainsCursor(cursor)
			if err != nil || !retained || cursor == head {
				return err
			}
			events, err = tx.ThreadEvents(threadID, cursor, 512)
			return err
		})
		if err != nil {
			return err
		}
		if !retained {
			items, seq, err := s.loadThreadInitialBatch(ctx, threadID, true, cursor, acceptBounded, opts)
			if err != nil {
				return err
			}
			for _, item := range items {
				if err := sendBatch([]any{item}); err != nil {
					return err
				}
			}
			cursor = seq
			continue
		}
		if len(events) > 0 {
			coalesced, _ := orchestration.CoalesceThreadReplayEvents(events)
			if err := sendCoalescedBatches(coalesced, maxThreadLiveBatchBytes, sendBatch); err != nil {
				return err
			}
		}
		if len(events) == 512 {
			cursor = events[len(events)-1].Sequence
			continue
		}
		cursor = head
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, ok := <-wake:
			if !ok {
				return nil
			}
		}
	}
}

func (s *Server) subscribeShellStream(ctx context.Context, p Object, send func(any) error) error {
	wake, unsubscribe := s.Store.Subscribe()
	defer unsubscribe()
	cursor, hasAfter := parseNonNegativeSeq(p["afterSequence"])
	if hasAfter {
		var resumable bool
		if err := s.Store.View(ctx, func(tx *store.Tx) error {
			var err error
			resumable, err = tx.CanReplay(cursor, maxShellResumeEvents)
			return err
		}); err != nil {
			return err
		}
		if !resumable {
			if p["httpSnapshotFallback"] == true {
				if err := send(Object{"kind": "snapshot-required"}); err != nil {
					return err
				}
				<-ctx.Done()
				return ctx.Err()
			}
			hasAfter = false
		}
	}
	if !hasAfter {
		shell, err := s.Engine.Shell(ctx)
		if err != nil {
			return err
		}
		cursor = shell["snapshotSequence"].(int64)
		if err = send(Object{"kind": "snapshot", "snapshot": shell}); err != nil {
			return err
		}
	}
	// Resume replays the promised cursor range. Live shell deltas are full
	// current rows, not patches: only their final sequence per thread matters.
	live := !hasAfter
	for {
		for {
			events, err := s.Store.Events(ctx, cursor, "", 512)
			if err != nil {
				return err
			}
			last := make(map[string]int64)
			if live && len(events) > 1 {
				for _, event := range events {
					if event.Kind != "shell" && event.ThreadID != "" {
						last[event.ThreadID] = event.Sequence
					}
				}
			}
			for _, event := range events {
				cursor = event.Sequence
				if event.Kind == "shell" {
					body := event.Body
					body["sequence"] = event.Sequence
					if err = send(body); err != nil {
						return err
					}
					continue
				}
				if event.ThreadID != "" && last[event.ThreadID] <= event.Sequence {
					shell, err := s.Engine.ThreadShell(ctx, event.ThreadID)
					if err != nil {
						return err
					}
					location := "active"
					if shell["archivedAt"] != nil {
						location = "archive"
					}
					if shell["deletedAt"] != nil {
						if err = send(Object{"kind": "thread.removed", "sequence": event.Sequence, "location": location, "threadId": event.ThreadID}); err != nil {
							return err
						}
					} else {
						if err = send(Object{"kind": "thread.updated", "sequence": event.Sequence, "location": location, "thread": shell}); err != nil {
							return err
						}
					}
				}
			}
			if len(events) < 512 {
				break
			}
		}
		live = true
		if p["requestCompletionMarker"] == true {
			if err := send(Object{"kind": "synchronized"}); err != nil {
				return err
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, ok := <-wake:
			if !ok {
				return nil
			}
		}
	}
}
