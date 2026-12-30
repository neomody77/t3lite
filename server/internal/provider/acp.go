package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

const acpMaxToolOutputBytes = 8 << 10

type acpModelInfo struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName,omitempty"`
	Description string `json:"description,omitempty"`
}

type acpOption struct {
	OptionID    string
	Name        string
	Kind        string
	Description string
}

type acpPendingRequest struct {
	rawID       any
	isQuestion  bool
	toolCallID  string
	options     []acpOption
	customReply func(result map[string]any) map[string]any
}

type acpSessionSetup struct {
	SupportsLogout  bool
	ProtocolVersion int
	SessionID       string
	AuthMethods     []string
	Models          []acpModelInfo
	CurrentModelID  string
	AvailableModes  []string
	CurrentModeID   string
	ConfigOptions   []map[string]any
}

type acpFlavor struct {
	driver                string
	displayName           string
	startArgs             func(cfg instanceConfig) []string
	startArgsForMode      func(cfg instanceConfig, runtimeMode string) []string
	clientCapabilities    map[string]any
	clientInfo            map[string]any
	initializeMeta        map[string]any
	sessionMeta           map[string]any
	cancelMeta            map[string]any
	supportsLoadSession   bool
	supportsResumeSession bool
	preferAuthMethod      func(cfg instanceConfig, available []string) string
	resolveMode           func(runtimeMode, interactionMode string, availableModes []string) (string, bool)
	configureSession      func(s *acpSession, req Request, mode string) error
	autoApprove           func(runtimeMode string, toolCall map[string]any, options []acpOption) (string, bool)
	parseQuestion         func(toolCall map[string]any, options []acpOption) (map[string]any, bool)
	handleExtRequest      func(s *acpSession, id any, method string, params map[string]any) (bool, error)
	handleCustomPrompt    func(s *acpSession, req Request) (bool, error)
	steerSupported        func(agentVersion string, initRes map[string]any) bool
	steerMethod           string
	steerBuildParams      func(s *acpSession, raw json.RawMessage) map[string]any
	steerResponseOK       func(res map[string]any) bool
}

type acpSession struct {
	agentVersion    string
	initResult      map[string]any
	quota           *quotaResponse
	ctx             context.Context
	p               *cliProcess
	run             *activeRun
	emit            eventSink
	flavor          acpFlavor
	cfg             instanceConfig
	runtimeMode     string
	seq             int
	sessionID       string
	turnID          string
	messageID       string
	sourceMessageID string
	toolSinceText   bool
	inHistoryReplay bool
	resumed         bool
	requests        map[string]acpPendingRequest
	tools           map[string]map[string]any
	toolOutputs     map[string]*acpBoundedText
	subagents       *acpSubagents
	setup           acpSessionSetup
	mcpServers      []MCPServer
}

type acpBoundedText struct {
	buf       strings.Builder
	truncated bool
}

func (b *acpBoundedText) append(chunk string) string {
	if chunk == "" || b.truncated {
		return ""
	}
	remain := acpMaxToolOutputBytes - b.buf.Len()
	if remain <= 0 {
		b.truncated = true
		return ""
	}
	if len(chunk) <= remain {
		b.buf.WriteString(chunk)
		return chunk
	}
	const marker = "\n...[truncated]\n"
	take := remain
	if take > len(marker) {
		take -= len(marker)
	} else {
		take = 0
	}
	delta := chunk[:take] + marker[:min(len(marker), remain)]
	b.buf.WriteString(delta)
	b.truncated = true
	return delta
}

func (b *acpBoundedText) String() string {
	return b.buf.String()
}

func (m *Manager) runACP(ctx context.Context, req Request, cfg instanceConfig, run *activeRun, emit eventSink, flavor acpFlavor) (err error) {
	mode, err := runtimeMode(req.RuntimeMode)
	if err != nil {
		return err
	}
	instKey := req.ProviderInstanceID + "\x00" + req.ThreadID
	inst := strings.TrimSpace(req.HostInstructions)
	instHash := ""
	sentInst := false
	if inst != "" && !strings.HasPrefix(strings.TrimSpace(req.Prompt), "/") {
		instHash = instructionsHash(inst)
		m.mu.Lock()
		alreadySent := m.sentInstructions[instKey] == instHash || (req.LastInstructionsHash != "" && req.LastInstructionsHash == instHash)
		m.mu.Unlock()
		if !alreadySent {
			req.Prompt = wrapACPInstructions(req.Prompt, inst)
			sentInst = true
		}
	}
	blocks, err := m.acpPromptBlocks(req)
	if err != nil {
		return err
	}
	cwd := req.Cwd
	if cwd == "" {
		cwd = m.config.BaseDir
	}
	s, err := startACPSessionWithMCP(ctx, cfg, cwd, flavor, req.ResumeID, mode, req.MCPServers, run, emit)
	if err != nil {
		return err
	}
	defer s.p.close()
	defer func() {
		if ctx.Err() != nil {
			s.p.cancelProcess()
		}
	}()
	defer func() {
		s.finishMessage()
		if s.subagents != nil {
			s.subagents.settle()
		}
		settleTools(s.tools, err, emit)
	}()

	if err = s.configureSession(req, mode); err != nil {
		return err
	}
	emit("session.started", map[string]any{
		"resumeId":       s.sessionID,
		"nativeThreadId": s.sessionID,
	})

	s.turnID = req.RunID
	if s.turnID == "" {
		s.turnID = "turn-1"
	}
	if s.flavor.handleCustomPrompt != nil {
		handled, customErr := s.flavor.handleCustomPrompt(s, req)
		if handled {
			if customErr != nil {
				return customErr
			}
			s.finishMessage()
			if s.subagents != nil {
				s.subagents.settle()
			}
			settleTools(s.tools, nil, emit)
			emit("turn.completed", map[string]any{
				"nativeTurnId":   s.turnID,
				"nativeThreadId": s.sessionID,
			})
			return nil
		}
	}
	promptRes, err := s.call("session/prompt", map[string]any{
		"sessionId": s.sessionID,
		"prompt":    blocks,
	})
	if err != nil {
		return err
	}
	if sentInst && instHash != "" {
		m.mu.Lock()
		m.sentInstructions[instKey] = instHash
		m.mu.Unlock()
	}
	stopReason := str(promptRes["stopReason"])
	s.finishMessage()
	if s.subagents != nil {
		s.subagents.settle()
	}
	settleTools(s.tools, nil, emit)
	completed := map[string]any{
		"nativeTurnId":   s.turnID,
		"nativeThreadId": s.sessionID,
	}
	if stopReason != "" {
		completed["stopReason"] = stopReason
	}
	emit("turn.completed", completed)
	return nil
}

func startACPSession(ctx context.Context, cfg instanceConfig, cwd string, flavor acpFlavor, resumeID, mode string, run *activeRun, emit eventSink) (*acpSession, error) {
	return startACPSessionWithMCP(ctx, cfg, cwd, flavor, resumeID, mode, nil, run, emit)
}

func startACPSessionWithMCP(ctx context.Context, cfg instanceConfig, cwd string, flavor acpFlavor, resumeID, mode string, mcpServers []MCPServer, run *activeRun, emit eventSink) (*acpSession, error) {
	s, err := initializeACP(ctx, cfg, cwd, flavor, mode, run, emit)
	if err != nil {
		return nil, err
	}
	s.mcpServers = mcpServers
	if err := s.openSession(cwd, resumeID); err != nil {
		s.p.cancelProcess()
		s.p.close()
		return nil, err
	}
	return s, nil
}

func initializeACP(ctx context.Context, cfg instanceConfig, cwd string, flavor acpFlavor, mode string, run *activeRun, emit eventSink) (*acpSession, error) {
	var args []string
	switch {
	case flavor.startArgsForMode != nil:
		args = flavor.startArgsForMode(cfg, mode)
	case flavor.startArgs != nil:
		args = flavor.startArgs(cfg)
	default:
		return nil, fmt.Errorf("%s: missing ACP start arguments", flavor.displayName)
	}
	p, err := startProcess(ctx, cfg, cwd, args)
	if err != nil {
		return nil, err
	}
	s := &acpSession{
		ctx:         ctx,
		p:           p,
		run:         run,
		emit:        emit,
		flavor:      flavor,
		cfg:         cfg,
		runtimeMode: mode,
		requests:    map[string]acpPendingRequest{},
		tools:       map[string]map[string]any{},
		toolOutputs: map[string]*acpBoundedText{},
	}
	if flavor.driver == "antigravity" && emit != nil {
		s.subagents = newACPSubagents(flavor.driver, emit)
	}
	if err := s.initialize(); err != nil {
		p.cancelProcess()
		p.close()
		return nil, err
	}
	return s, nil
}

func (s *acpSession) initialize() error {
	caps := s.flavor.clientCapabilities
	if caps == nil {
		caps = map[string]any{
			"fs":       map[string]any{"readTextFile": false, "writeTextFile": false},
			"terminal": false,
		}
	}
	info := s.flavor.clientInfo
	if info == nil {
		info = map[string]any{
			"name":    "t3lite",
			"title":   "T3lite",
			"version": "0.1.0",
		}
	}
	initParams := map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": caps,
		"clientInfo":         info,
	}
	if len(s.flavor.initializeMeta) > 0 {
		initParams["_meta"] = cloneMap(s.flavor.initializeMeta)
	}
	res, err := s.call("initialize", initParams)
	if err != nil {
		return err
	}
	s.initResult = cloneMap(res)
	if pv, ok := asInt(res["protocolVersion"]); ok && pv > 0 {
		s.setup.ProtocolVersion = pv
	} else {
		s.setup.ProtocolVersion = 1
	}
	s.agentVersion = str(obj(res["agentInfo"])["version"])
	s.setup.SupportsLogout = obj(obj(obj(res["agentCapabilities"])["auth"])["logout"]) != nil
	s.setup.AuthMethods = extractACPAuthMethods(res["authMethods"])
	if s.run != nil {
		switch {
		case s.flavor.steerSupported != nil:
			s.run.steering.acpSupported.Store(s.flavor.steerSupported(s.agentVersion, res))
		case s.flavor.driver == "antigravity":
			s.run.steering.acpSupported.Store(antigravityPromptSteering(s.agentVersion))
		}
	}
	return nil
}

var acpAgentVersion = regexp.MustCompile(`^v?(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?(?:\+[0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*)?$`)

// Earlier agents queue a second prompt instead of steering the live turn.
func antigravityPromptSteering(version string) bool {
	parts := acpAgentVersion.FindStringSubmatch(strings.TrimSpace(version))
	if parts == nil {
		return false
	}
	return acpVersionAtLeast(parts, [3]int{1, 5, 0})
}
func acpVersionAtLeast(parts []string, minimumVersion [3]int) bool {
	if parts == nil {
		return false
	}
	for i, minimum := range minimumVersion {
		n, err := strconv.Atoi(parts[i+1])
		if err != nil {
			return false
		}
		if n != minimum {
			return n > minimum
		}
	}
	return parts[4] == ""
}

func (s *acpSession) openSession(cwd, resumeID string) error {
	preferredAuth := ""
	if s.flavor.preferAuthMethod != nil {
		preferredAuth = s.flavor.preferAuthMethod(s.cfg, s.setup.AuthMethods)
	}

	withSessionMeta := func(params map[string]any) map[string]any {
		if len(s.flavor.sessionMeta) > 0 {
			params["_meta"] = deepMerge(obj(params["_meta"]), s.flavor.sessionMeta)
		}
		return params
	}
	mcpPayload := acpMCPServersPayload(s.mcpServers, s.setup.ProtocolVersion)
	tryResumeOrLoad := func() (map[string]any, string, error) {
		if resumeID == "" {
			return nil, "", errors.New("no resume id")
		}
		if s.flavor.supportsResumeSession {
			s.inHistoryReplay = true
			res, err := s.call("session/resume", withSessionMeta(map[string]any{
				"sessionId":  resumeID,
				"cwd":        cwd,
				"mcpServers": mcpPayload,
			}))
			if err != nil && len(mcpPayload) > 0 && isACPMCPRejectedError(err) {
				res, err = s.call("session/resume", withSessionMeta(map[string]any{
					"sessionId":  resumeID,
					"cwd":        cwd,
					"mcpServers": []any{},
				}))
			}
			s.inHistoryReplay = false
			if err == nil {
				sid := str(res["sessionId"])
				if sid == "" {
					sid = resumeID
				}
				return res, sid, nil
			}
			if !s.flavor.supportsLoadSession || !isACPMethodNotFoundError(err) {
				if isACPSessionMissingError(err) {
					return nil, "", err
				}
				return nil, "", err
			}
		}
		if s.flavor.supportsLoadSession {
			s.inHistoryReplay = true
			res, err := s.call("session/load", withSessionMeta(map[string]any{
				"sessionId":  resumeID,
				"cwd":        cwd,
				"mcpServers": mcpPayload,
			}))
			if err != nil && len(mcpPayload) > 0 && isACPMCPRejectedError(err) {
				res, err = s.call("session/load", withSessionMeta(map[string]any{
					"sessionId":  resumeID,
					"cwd":        cwd,
					"mcpServers": []any{},
				}))
			}
			s.inHistoryReplay = false
			if err == nil {
				sid := str(res["sessionId"])
				if sid == "" {
					sid = resumeID
				}
				return res, sid, nil
			}
			return nil, "", err
		}
		return nil, "", errors.New("resume/load unsupported")
	}

	var res map[string]any
	var sessionID string
	var err error
	if resumeID != "" {
		res, sessionID, err = tryResumeOrLoad()
		if err != nil {
			if isACPAuthRequiredError(err) && preferredAuth != "" {
				if authErr := s.authenticate(preferredAuth); authErr != nil {
					return authErr
				}
				res, sessionID, err = tryResumeOrLoad()
			}
			if err != nil && !isACPSessionMissingError(err) && !isACPMethodNotFoundError(err) {
				return err
			}
			res = nil
			sessionID = ""
		}
	}

	if res == nil {
		res, err = s.call("session/new", withSessionMeta(map[string]any{
			"cwd":        cwd,
			"mcpServers": mcpPayload,
		}))
		if err != nil && len(mcpPayload) > 0 && isACPMCPRejectedError(err) {
			mcpPayload = []any{}
			res, err = s.call("session/new", withSessionMeta(map[string]any{
				"cwd":        cwd,
				"mcpServers": mcpPayload,
			}))
		}
		if err != nil && isACPAuthRequiredError(err) && preferredAuth != "" {
			if authErr := s.authenticate(preferredAuth); authErr != nil {
				return authErr
			}
			res, err = s.call("session/new", withSessionMeta(map[string]any{
				"cwd":        cwd,
				"mcpServers": mcpPayload,
			}))
		}
		if err != nil {
			return err
		}
		sessionID = str(res["sessionId"])
	} else {
		s.resumed = true
	}
	if sessionID == "" {
		return fmt.Errorf("%s did not return an ACP sessionId", s.flavor.displayName)
	}

	s.sessionID = sessionID
	s.setup.SessionID = sessionID
	s.setup.Models, s.setup.CurrentModelID = extractACPModels(res)
	s.setup.AvailableModes, s.setup.CurrentModeID = extractACPModes(res)
	s.setup.ConfigOptions = extractACPConfigOptions(res)
	cancelParams := map[string]any{"sessionId": s.sessionID}
	if len(s.flavor.cancelMeta) > 0 {
		cancelParams["_meta"] = cloneMap(s.flavor.cancelMeta)
	}
	s.p.setInterrupt(map[string]any{
		"jsonrpc": "2.0",
		"method":  "session/cancel",
		"params":  cancelParams,
	})
	return nil
}

func (s *acpSession) authenticate(methodID string) error {
	_, err := s.call("authenticate", map[string]any{"methodId": methodID})
	return err
}

func (s *acpSession) configureSession(req Request, mode string) error {
	if s.flavor.configureSession != nil {
		return s.flavor.configureSession(s, req, mode)
	}
	if model := modelID(req.Model); model != "" && (s.resumed || model != s.setup.CurrentModelID) {
		if err := s.setModel(model); err != nil {
			return err
		}
	}
	if s.flavor.resolveMode != nil {
		if targetMode, ok := s.flavor.resolveMode(mode, req.InteractionMode, s.setup.AvailableModes); ok && targetMode != "" && targetMode != s.setup.CurrentModeID {
			if _, err := s.call("session/set_mode", map[string]any{
				"sessionId": s.sessionID,
				"modeId":    targetMode,
			}); err != nil {
				return err
			}
			s.setup.CurrentModeID = targetMode
		}
	}
	if effort := firstNonEmpty(strings.TrimSpace(str(req.Options["effort"])), strings.TrimSpace(str(req.Options["reasoningEffort"]))); effort != "" {
		if opt, ok := s.findConfigOption("effort", "reasoningEffort", "thought_level", "effortLevel"); ok {
			vals := s.configOptionValues(opt)
			if (len(vals) == 0 || hasString(vals, effort)) && str(opt["currentValue"]) != effort {
				if err := s.setConfigOption(str(opt["id"]), effort); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (s *acpSession) findConfigOption(keys ...string) (map[string]any, bool) {
	for _, opt := range s.setup.ConfigOptions {
		id := strings.ToLower(str(opt["id"]))
		cat := strings.ToLower(str(opt["category"]))
		for _, key := range keys {
			k := strings.ToLower(key)
			if id == k || cat == k {
				return opt, true
			}
		}
	}
	return nil, false
}

func (s *acpSession) configOptionValues(opt map[string]any) []string {
	var out []string
	if vals, ok := opt["options"].([]any); ok {
		for _, entry := range vals {
			switch v := entry.(type) {
			case string:
				if v != "" {
					out = append(out, v)
				}
			case map[string]any:
				if val := str(v["value"]); val != "" {
					out = append(out, val)
				} else if val := str(v["id"]); val != "" {
					out = append(out, val)
				}
			}
		}
	}
	return out
}

func (s *acpSession) setConfigOption(configID, value string) error {
	res, err := s.call("session/set_config_option", map[string]any{
		"sessionId": s.sessionID,
		"configId":  configID,
		"value":     value,
	})
	if err != nil {
		return err
	}
	if opts := extractACPConfigOptions(res); opts != nil {
		s.setup.ConfigOptions = opts
	}
	return nil
}

func (s *acpSession) setModel(model string) error {
	return s.setModelWithMeta(model, nil)
}

func (s *acpSession) setModelWithMeta(model string, meta map[string]any) error {
	if IsDisallowedModelSlug(model) {
		return fmt.Errorf("model %q is not supported in t3lite", model)
	}
	if len(meta) == 0 {
		for _, opt := range s.setup.ConfigOptions {
			cat := strings.ToLower(str(opt["category"]))
			id := str(opt["id"])
			if cat == "model" || strings.EqualFold(id, "model") {
				if err := s.setConfigOption(id, model); err != nil {
					return err
				}
				s.setup.CurrentModelID = model
				return nil
			}
		}
	}
	params := map[string]any{
		"sessionId": s.sessionID,
		"modelId":   model,
	}
	if len(meta) > 0 {
		params["_meta"] = cloneMap(meta)
	}
	if _, err := s.call("session/set_model", params); err != nil {
		if isACPMethodNotFoundError(err) && s.setup.CurrentModelID == model {
			return nil
		}
		return err
	}
	s.setup.CurrentModelID = model
	return nil
}

func (s *acpSession) call(method string, params map[string]any) (map[string]any, error) {
	s.seq++
	id := s.seq
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
	}
	if params != nil {
		payload["params"] = params
	}
	if err := s.p.write(payload); err != nil {
		return nil, err
	}
	var respCh <-chan response
	steer := &steering{}
	if s.run != nil {
		respCh = s.run.responses
		if method == "session/prompt" {
			if s.run.steering.acpSupported.Load() {
				steer = &s.run.steering
				steer.ready.Store(true)
				defer steer.ready.Store(false)
			}
			s.emit("turn.started", map[string]any{"nativeTurnId": s.turnID, "nativeThreadId": s.sessionID})
		}
	}

	// Each prompt has a terminal response. The older end_turn is not a steer
	// acknowledgement, and a caller timing out doesn't stop the new prompt.
	outstanding := map[string]int{strconv.Itoa(id): id}
	steerRPC := map[string]bool{}
	var latest int
	var result map[string]any
	for len(outstanding) != 0 {
		select {
		case <-s.ctx.Done():
			return nil, s.ctx.Err()
		case <-steer.cancelled:
			steer.pruneCancelled()
		case r := <-steer.inbox():
			if s.flavor.steerMethod != "" && s.flavor.steerBuildParams != nil {
				if steer.send(s.p, r, map[string]any{
					"jsonrpc": "2.0", "id": r.id, "method": s.flavor.steerMethod,
					"params": s.flavor.steerBuildParams(s, r.input),
				}) {
					s.seq++
					outstanding[r.id] = s.seq
					steerRPC[r.id] = true
				}
			} else if steer.send(s.p, r, map[string]any{
				"jsonrpc": "2.0", "id": r.id, "method": "session/prompt",
				"params": map[string]any{"sessionId": s.sessionID, "prompt": r.input},
			}) {
				s.finishMessage()
				s.seq++
				outstanding[r.id] = s.seq
			}
		case err := <-steer.written:
			if err != nil {
				delete(outstanding, steer.writingID)
				delete(steerRPC, steer.writingID)
			}
			steer.wrote(err)
		case reply := <-respCh:
			pending, ok := s.requests[reply.id]
			if !ok {
				continue
			}
			delete(s.requests, reply.id)
			var responseResult map[string]any
			if pending.customReply != nil {
				responseResult = pending.customReply(reply.result)
			} else {
				responseResult = map[string]any{"outcome": acpPermissionOutcome(pending, reply.result)}
			}
			if err := s.p.write(map[string]any{
				"jsonrpc": "2.0",
				"id":      pending.rawID,
				"result":  responseResult,
			}); err != nil {
				return nil, err
			}
		case frame, ok := <-s.p.frames:
			if !ok {
				return nil, s.p.exitError(s.ctx)
			}
			if frame.err != nil {
				return nil, fmt.Errorf("invalid %s ACP JSON stream: %w", s.flavor.displayName, frame.err)
			}
			msg := frame.data
			if msg["method"] != nil {
				if err := s.handle(msg); err != nil {
					return nil, err
				}
				continue
			}
			key := fmt.Sprint(msg["id"])
			seq, known := outstanding[key]
			if !known {
				continue
			}
			delete(outstanding, key)
			if steerRPC[key] {
				delete(steerRPC, key)
				if e := obj(msg["error"]); e != nil {
					steer.finish(key, fmt.Errorf("%s %s: %s", s.flavor.displayName, s.flavor.steerMethod, formatProtocolError(e)))
					continue
				}
				res := obj(msg["result"])
				if res == nil {
					res = map[string]any{}
				}
				if s.flavor.steerResponseOK != nil && !s.flavor.steerResponseOK(res) {
					steer.finish(key, fmt.Errorf("%w: %s %s rejected steer", ErrSteerUnconfirmed, s.flavor.displayName, s.flavor.steerMethod))
					continue
				}
				steer.finish(key, nil)
				continue
			}
			hasNewerOutstanding := latest > seq
			if !hasNewerOutstanding {
				for _, outSeq := range outstanding {
					if outSeq > seq {
						hasNewerOutstanding = true
						break
					}
				}
			}
			if method == "session/prompt" && obj(msg["error"]) == nil && str(obj(msg["result"])["stopReason"]) == "cancelled" && hasNewerOutstanding && s.ctx.Err() == nil {
				if usage := obj(obj(msg["result"])["usage"]); usage != nil && s.emit != nil {
					s.emit("usage", usage)
				}
				if seq != id {
					steer.finish(key, nil)
				}
				continue
			}
			res, err := s.callResult(method, msg, seq != id)
			if seq != id {
				steer.finish(key, err)
				if err != nil && (err != context.Canceled || len(outstanding) != 0) {
					continue
				}
			}
			if err != nil {
				return nil, err
			}
			if method == "session/prompt" {
				if usage := obj(res["usage"]); usage != nil && s.emit != nil {
					s.emit("usage", usage)
				}
				if res["stopReason"] == "cancelled" {
					return nil, context.Canceled
				}
			}
			if seq > latest {
				latest, result = seq, res
			}
		}
	}
	return result, nil
}

func (s *acpSession) callResult(method string, msg map[string]any, isSteer bool) (map[string]any, error) {
	if e := obj(msg["error"]); e != nil {
		if s.flavor.driver == "antigravity" && method == "session/new" {
			code, _ := asInt(e["code"])
			if code == -32000 || (code == -32603 && strings.HasPrefix(str(e["message"]), "No browser is available here")) {
				return nil, errAntigravityAuthRequired
			}
		}
		return nil, fmt.Errorf("%s %s: %s", s.flavor.displayName, method, formatProtocolError(e))
	}
	result := obj(msg["result"])
	if isSteer {
		switch str(result["stopReason"]) {
		case "end_turn", "max_tokens", "max_turn_requests", "refusal":
		case "cancelled":
			return nil, context.Canceled
		default:
			return nil, fmt.Errorf("%w: %s %s returned an invalid stopReason", ErrSteerUnconfirmed, s.flavor.displayName, method)
		}
	}
	if msg["result"] == nil {
		return map[string]any{}, nil
	}
	if result == nil {
		return nil, fmt.Errorf("%s %s returned no result object", s.flavor.displayName, method)
	}
	return result, nil
}

func (s *acpSession) handle(msg map[string]any) error {
	method := str(msg["method"])
	if method == "" {
		return nil
	}
	params := cloneMap(obj(msg["params"]))
	if id, hasID := msg["id"]; hasID && id != nil {
		return s.handleClientRequest(id, method, params)
	}
	if method == "session/update" {
		if s.inHistoryReplay {
			return nil
		}
		return s.handleSessionUpdate(params)
	}
	if s.emit != nil {
		s.emit("provider.notification", map[string]any{"method": method, "params": params})
	}
	return nil
}

func (s *acpSession) handleClientRequest(id any, method string, params map[string]any) error {
	if method != "session/request_permission" {
		if s.flavor.handleExtRequest != nil {
			handled, err := s.flavor.handleExtRequest(s, id, method, params)
			if handled {
				return err
			}
		}
		return s.p.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"error": map[string]any{
				"code":    -32601,
				"message": "unsupported ACP client request: " + method,
			},
		})
	}
	toolCall := cloneMap(obj(params["toolCall"]))
	toolCallID := str(toolCall["toolCallId"])
	opts := parseACPOptions(params["options"])
	if s.flavor.parseQuestion != nil {
		if questionPayload, ok := s.flavor.parseQuestion(toolCall, opts); ok {
			if s.run == nil || s.emit == nil {
				return s.p.write(map[string]any{
					"jsonrpc": "2.0",
					"id":      id,
					"result":  map[string]any{"outcome": map[string]any{"outcome": "cancelled"}},
				})
			}
			reqID := nativeRequestID(id)
			payload := cloneMap(questionPayload)
			payload["requestId"] = reqID
			payload["method"] = method
			payload["toolCallId"] = toolCallID
			payload["options"] = params["options"]
			s.requests[reqID] = acpPendingRequest{
				rawID:      id,
				isQuestion: true,
				toolCallID: toolCallID,
				options:    opts,
			}
			s.emit("question.requested", payload)
			return nil
		}
	}
	if s.flavor.autoApprove != nil {
		if optionID, ok := s.flavor.autoApprove(s.runtimeMode, toolCall, opts); ok && optionID != "" {
			return s.p.write(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"result": map[string]any{
					"outcome": map[string]any{
						"outcome":  "selected",
						"optionId": optionID,
					},
				},
			})
		}
	}
	if s.run == nil || s.emit == nil {
		return s.p.write(map[string]any{
			"jsonrpc": "2.0",
			"id":      id,
			"result":  map[string]any{"outcome": map[string]any{"outcome": "cancelled"}},
		})
	}
	reqID := nativeRequestID(id)
	s.requests[reqID] = acpPendingRequest{
		rawID:      id,
		isQuestion: false,
		toolCallID: toolCallID,
		options:    opts,
	}
	title := str(toolCall["title"])
	if title == "" {
		title = str(toolCall["kind"])
	}
	if title == "" {
		title = "Permission request"
	}
	payload := map[string]any{
		"requestId":  reqID,
		"method":     method,
		"toolCallId": toolCallID,
		"toolName":   title,
		"title":      title,
		"kind":       str(toolCall["kind"]),
		"options":    params["options"],
	}
	if rawInput, exists := toolCall["rawInput"]; exists && rawInput != nil {
		payload["input"] = rawInput
		payload["rawInput"] = rawInput
	}
	if locations, exists := toolCall["locations"]; exists && locations != nil {
		payload["locations"] = locations
	}
	s.emit("approval.requested", payload)
	return nil
}

func (s *acpSession) handleSessionUpdate(params map[string]any) error {
	if s.quota != nil {
		return s.quota.update(params)
	}
	if s.emit == nil {
		return nil
	}
	update := obj(params["update"])
	if update == nil {
		return nil
	}
	kind := str(update["sessionUpdate"])
	switch kind {
	case "agent_message_chunk":
		if text := acpContentText(update["content"]); text != "" {
			s.emit("text.delta", map[string]any{
				"messageId": s.currentMessageID(str(update["messageId"])),
				"delta":     text,
			})
		}
	case "agent_thought_chunk":
		if text := acpContentText(update["content"]); text != "" {
			s.finishMessage()
			s.emit("reasoning.delta", map[string]any{
				"delta": text,
			})
		}
	case "tool_call", "tool_call_update":
		s.handleToolUpdate(kind, update)
	case "current_mode_update":
		if modeID := str(update["currentModeId"]); modeID != "" {
			s.setup.CurrentModeID = modeID
		}
		s.emit("provider.notification", map[string]any{"method": "session/update", "params": params})
	case "config_option_update":
		if opts := extractACPConfigOptionsFromSlice(update["configOptions"]); opts != nil {
			s.setup.ConfigOptions = opts
		}
		s.emit("provider.notification", map[string]any{"method": "session/update", "params": params})
	case "usage_update":
		if usage := obj(update["usage"]); usage != nil {
			s.emit("usage", usage)
		} else {
			s.emit("usage", cloneMap(update))
		}
	default:
		s.emit("provider.notification", map[string]any{"method": "session/update", "params": params})
	}
	return nil
}

func (s *acpSession) currentMessageID(sourceID string) string {
	// Across a tool, only an explicit matching ACP message ID proves continuity.
	if s.sourceMessageID != "" && sourceID != s.sourceMessageID && (sourceID != "" || s.toolSinceText) {
		s.finishMessage()
	}
	s.toolSinceText = false
	if sourceID != "" {
		s.sourceMessageID = sourceID
	}
	if s.messageID == "" {
		s.messageID = "msg:acp:" + uuid.NewString()
	}
	return s.messageID
}

func (s *acpSession) finishMessage() {
	if s.messageID == "" {
		return
	}
	id := s.messageID
	s.messageID = ""
	s.sourceMessageID = ""
	s.toolSinceText = false
	if s.emit != nil {
		s.emit("text.completed", map[string]any{"messageId": id})
	}
}

func (s *acpSession) handleToolUpdate(kind string, update map[string]any) {
	id := str(update["toolCallId"])
	if id == "" {
		return
	}
	if s.subagents != nil && s.subagents.handleToolUpdate(update) {
		s.finishMessage()
		return
	}
	item, existing := s.tools[id]
	if !existing {
		if s.sourceMessageID == "" {
			s.finishMessage()
		} else {
			s.toolSinceText = true
		}
		toolName := str(update["title"])
		if toolName == "" {
			toolName = str(update["kind"])
		}
		if toolName == "" {
			toolName = "tool"
		}
		item = map[string]any{
			"itemId":         id,
			"toolCallId":     id,
			"toolName":       toolName,
			"title":          str(update["title"]),
			"kind":           str(update["kind"]),
			"nativeThreadId": s.sessionID,
			"nativeTurnId":   s.turnID,
		}
		if rawInput, ok := update["rawInput"]; ok && rawInput != nil {
			item["input"] = rawInput
			item["rawInput"] = rawInput
		}
		if locs, ok := update["locations"]; ok && locs != nil {
			item["locations"] = locs
		}
		s.tools[id] = item
		s.toolOutputs[id] = &acpBoundedText{}
		s.emit("tool.started", cloneMap(item))
	} else {
		if title := str(update["title"]); title != "" {
			item["title"] = title
			item["toolName"] = title
		}
		if tk := str(update["kind"]); tk != "" {
			item["kind"] = tk
		}
		if rawInput, ok := update["rawInput"]; ok && rawInput != nil {
			item["input"] = rawInput
			item["rawInput"] = rawInput
		}
		if locs, ok := update["locations"]; ok && locs != nil {
			item["locations"] = locs
		}
	}

	if chunk := acpToolContentText(update["content"]); chunk != "" {
		buf := s.toolOutputs[id]
		if buf == nil {
			buf = &acpBoundedText{}
			s.toolOutputs[id] = buf
		}
		if delta := buf.append(chunk); delta != "" {
			s.emit("tool.delta", map[string]any{
				"itemId": id,
				"delta":  delta,
			})
		}
	}

	status := strings.ToLower(str(update["status"]))
	if status == "completed" || status == "failed" || status == "cancelled" || status == "error" {
		doneItem := cloneMap(item)
		switch status {
		case "completed":
			doneItem["status"] = "completed"
		case "cancelled":
			doneItem["status"] = "interrupted"
		default:
			doneItem["status"] = "failed"
		}
		if rawOut, ok := update["rawOutput"]; ok && rawOut != nil {
			bounded := acpBoundOutputValue(rawOut)
			doneItem["rawOutput"] = bounded
			doneItem["result"] = bounded
		} else if buf := s.toolOutputs[id]; buf != nil && buf.String() != "" {
			doneItem["result"] = buf.String()
		}
		delete(s.tools, id)
		delete(s.toolOutputs, id)
		s.emit("tool.completed", doneItem)
	} else if kind == "tool_call" && status != "" {
		item["status"] = status
	}
}

func (m *Manager) acpPromptBlocks(req Request) ([]any, error) {
	prompt, err := m.promptWithAttachments(req)
	if err != nil {
		return nil, err
	}
	return []any{map[string]any{"type": "text", "text": prompt}}, nil
}

func acpContentText(raw any) string {
	switch v := raw.(type) {
	case string:
		return v
	case map[string]any:
		if str(v["type"]) == "text" || v["type"] == nil {
			return str(v["text"])
		}
	case []any:
		var parts []string
		for _, item := range v {
			if text := acpContentText(item); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "")
	}
	return ""
}

func acpToolContentText(raw any) string {
	items, ok := raw.([]any)
	if !ok {
		return acpContentText(raw)
	}
	var parts []string
	for _, entry := range items {
		m := obj(entry)
		if m == nil {
			continue
		}
		switch str(m["type"]) {
		case "content", "":
			if nested := m["content"]; nested != nil {
				if t := acpContentText(nested); t != "" {
					parts = append(parts, t)
				}
			} else if t := str(m["text"]); t != "" {
				parts = append(parts, t)
			}
		case "diff":
			p := str(m["path"])
			if p == "" {
				p = "file"
			}
			parts = append(parts, fmt.Sprintf("[diff %s]", p))
		case "terminal":
			if id := str(m["terminalId"]); id != "" {
				parts = append(parts, fmt.Sprintf("[terminal %s]", id))
			}
		}
	}
	return strings.Join(parts, "\n")
}

func acpBoundOutputValue(raw any) any {
	switch v := raw.(type) {
	case string:
		if len(v) <= acpMaxToolOutputBytes {
			return v
		}
		return v[:acpMaxToolOutputBytes] + "\n...[truncated]"
	default:
		b, err := json.Marshal(v)
		if err != nil || len(b) <= acpMaxToolOutputBytes {
			return v
		}
		return string(b[:acpMaxToolOutputBytes]) + "\n...[truncated]"
	}
}

func extractACPAuthMethods(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, item := range items {
		id := str(obj(item)["id"])
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

func extractACPModels(res map[string]any) ([]acpModelInfo, string) {
	modelsObj := obj(res["models"])
	current := ""
	var rawList []any
	if modelsObj != nil {
		current = str(modelsObj["currentModelId"])
		if current == "" {
			current = str(modelsObj["current"])
		}
		if list, ok := modelsObj["availableModels"].([]any); ok {
			rawList = list
		} else if list, ok := modelsObj["models"].([]any); ok {
			rawList = list
		}
	} else if list, ok := res["models"].([]any); ok {
		rawList = list
	}
	var out []acpModelInfo
	seen := map[string]bool{}
	appendItem := func(id, name, desc string) {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] || IsDisallowedModelSlug(id) {
			return
		}
		seen[id] = true
		if name == "" {
			name = id
		}
		out = append(out, acpModelInfo{
			ID:          id,
			DisplayName: name,
			Description: desc,
		})
	}
	for _, entry := range rawList {
		switch v := entry.(type) {
		case string:
			appendItem(v, v, "")
		case map[string]any:
			id := str(v["modelId"])
			if id == "" {
				id = str(v["id"])
			}
			if id == "" {
				id = str(v["slug"])
			}
			name := str(v["name"])
			if name == "" {
				name = str(v["displayName"])
			}
			appendItem(id, name, str(v["description"]))
		}
	}
	if len(out) == 0 {
		for _, opt := range extractACPConfigOptions(res) {
			if strings.ToLower(str(opt["category"])) != "model" && !strings.EqualFold(str(opt["id"]), "model") {
				continue
			}
			if current == "" {
				current = str(opt["currentValue"])
			}
			if vals, ok := opt["options"].([]any); ok {
				for _, val := range vals {
					m := obj(val)
					if m == nil {
						continue
					}
					appendItem(str(m["value"]), str(m["name"]), str(m["description"]))
				}
			}
		}
	}
	return out, current
}

func extractACPModes(res map[string]any) ([]string, string) {
	modesObj := obj(res["modes"])
	if modesObj == nil {
		return nil, ""
	}
	current := str(modesObj["currentModeId"])
	if current == "" {
		current = str(modesObj["current"])
	}
	rawList, _ := modesObj["availableModes"].([]any)
	var out []string
	seen := map[string]bool{}
	for _, entry := range rawList {
		var id string
		switch v := entry.(type) {
		case string:
			id = v
		case map[string]any:
			id = str(v["id"])
			if id == "" {
				id = str(v["modeId"])
			}
		}
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out, current
}

func extractACPConfigOptions(res map[string]any) []map[string]any {
	return extractACPConfigOptionsFromSlice(res["configOptions"])
}

func extractACPConfigOptionsFromSlice(raw any) []map[string]any {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []map[string]any
	for _, item := range list {
		if m := obj(item); m != nil {
			out = append(out, cloneMap(m))
		}
	}
	return out
}

func parseACPOptions(raw any) []acpOption {
	list, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]acpOption, 0, len(list))
	for _, entry := range list {
		m := obj(entry)
		if m == nil {
			continue
		}
		id := str(m["optionId"])
		if id == "" {
			id = str(m["id"])
		}
		if id == "" {
			continue
		}
		out = append(out, acpOption{
			OptionID:    id,
			Name:        str(m["name"]),
			Kind:        strings.ToLower(str(m["kind"])),
			Description: str(m["description"]),
		})
	}
	return out
}

func pickACPOptionByKinds(options []acpOption, kinds ...string) (string, bool) {
	for _, kind := range kinds {
		for _, opt := range options {
			if strings.EqualFold(opt.Kind, kind) {
				return opt.OptionID, true
			}
		}
	}
	return "", false
}

func acpPermissionOutcome(pending acpPendingRequest, result map[string]any) map[string]any {
	if outcome := obj(result["outcome"]); outcome != nil {
		return cloneMap(outcome)
	}
	if answers := obj(result["answers"]); answers != nil || pending.isQuestion {
		if choice := extractAnswerSelection(answers, pending.toolCallID); choice != "" {
			if matched := matchACPOption(pending.options, choice); matched != "" {
				return map[string]any{"outcome": "selected", "optionId": matched}
			}
		}
		if decision := strings.TrimSpace(str(result["decision"])); decision == "" {
			return map[string]any{"outcome": "cancelled"}
		}
	}
	decision := strings.TrimSpace(str(result["decision"]))
	if decision == "" {
		switch strings.ToLower(strings.TrimSpace(str(result["behavior"]))) {
		case "allow":
			decision = "accept"
		case "deny":
			decision = "decline"
		}
	}
	switch decision {
	case "accept", "allow":
		if id, ok := pickACPOptionByKinds(pending.options, "allow_once", "allow_always"); ok {
			return map[string]any{"outcome": "selected", "optionId": id}
		}
		for _, opt := range pending.options {
			if !strings.HasPrefix(opt.Kind, "reject") {
				return map[string]any{"outcome": "selected", "optionId": opt.OptionID}
			}
		}
	case "acceptForSession", "acceptAlways", "allow_always":
		if id, ok := pickACPOptionByKinds(pending.options, "allow_always", "allow_once"); ok {
			return map[string]any{"outcome": "selected", "optionId": id}
		}
		for _, opt := range pending.options {
			if !strings.HasPrefix(opt.Kind, "reject") {
				return map[string]any{"outcome": "selected", "optionId": opt.OptionID}
			}
		}
	case "decline", "deny":
		if id, ok := pickACPOptionByKinds(pending.options, "reject_once", "reject_always"); ok {
			return map[string]any{"outcome": "selected", "optionId": id}
		}
	case "cancel":
		return map[string]any{"outcome": "cancelled"}
	}
	return map[string]any{"outcome": "cancelled"}
}

func extractAnswerSelection(answers map[string]any, preferredKey string) string {
	if len(answers) == 0 {
		return ""
	}
	extractValue := func(v any) string {
		switch x := v.(type) {
		case string:
			return strings.TrimSpace(x)
		case map[string]any:
			if arr, ok := x["answers"].([]any); ok {
				for _, item := range arr {
					if s := strings.TrimSpace(str(item)); s != "" {
						return s
					}
				}
			}
			for _, k := range []string{"optionId", "id", "value", "label", "text"} {
				if s := strings.TrimSpace(str(x[k])); s != "" {
					return s
				}
			}
		case []any:
			for _, item := range x {
				if s := strings.TrimSpace(str(item)); s != "" {
					return s
				}
			}
		}
		return ""
	}
	if preferredKey != "" {
		if val, ok := answers[preferredKey]; ok {
			if s := extractValue(val); s != "" {
				return s
			}
		}
	}
	keys := make([]string, 0, len(answers))
	for k := range answers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if s := extractValue(answers[k]); s != "" {
			return s
		}
	}
	return ""
}

func matchACPOption(options []acpOption, choice string) string {
	choiceTrimmed := strings.TrimSpace(choice)
	if choiceTrimmed == "" {
		return ""
	}
	for _, opt := range options {
		if opt.OptionID == choiceTrimmed || strings.EqualFold(opt.OptionID, choiceTrimmed) {
			return opt.OptionID
		}
	}
	for _, opt := range options {
		if opt.Name != "" && strings.EqualFold(strings.TrimSpace(opt.Name), choiceTrimmed) {
			return opt.OptionID
		}
	}
	if idx, err := strconv.Atoi(choiceTrimmed); err == nil && idx >= 1 && idx <= len(options) {
		return options[idx-1].OptionID
	}
	return ""
}

func isACPMethodNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "-32601") || strings.Contains(msg, "method not found") || strings.Contains(msg, "not implemented")
}

func isACPSessionMissingError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "not found") || strings.Contains(msg, "unknown session") || strings.Contains(msg, "no such session") || strings.Contains(msg, "-32002")
}

func isACPAuthRequiredError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "auth") || strings.Contains(msg, "unauthenticated") || strings.Contains(msg, "login") || strings.Contains(msg, "credential")
}

func asInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	case json.Number:
		n, err := x.Int64()
		return int(n), err == nil
	default:
		return 0, false
	}
}

func hasString(list []string, target string) bool {
	return slices.Contains(list, target)
}
