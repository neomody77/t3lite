package turnrunner

import (
	"errors"

	"t3lite.local/server/internal/provider"
)

const InternalTurnRunnerFlag = "--internal-turn-runner"

var ErrDetachedForUpgrade = errors.New("turn runner detached for upgrade")

type StartRequest struct {
	RunID                string               `json:"runId"`
	ThreadID             string               `json:"threadId"`
	Cwd                  string               `json:"cwd"`
	Prompt               string               `json:"prompt"`
	ProviderInstanceID   string               `json:"providerInstanceId"`
	Model                string               `json:"model"`
	RuntimeMode          string               `json:"runtimeMode"`
	InteractionMode      string               `json:"interactionMode"`
	Attachments          []any                `json:"attachments,omitempty"`
	Context              any                  `json:"context,omitempty"`
	Options              map[string]any       `json:"options,omitempty"`
	Instance             map[string]any       `json:"instance,omitempty"`
	ResumeID             string               `json:"resumeId,omitempty"`
	FreshContext         bool                 `json:"freshContext,omitempty"`
	Fork                 *provider.ForkSource `json:"fork,omitempty"`
	MCPServers           []provider.MCPServer `json:"mcpServers,omitempty"`
	HostInstructions     string               `json:"hostInstructions,omitempty"`
	LastInstructionsHash string               `json:"lastInstructionsHash,omitempty"`
	ExtraEnv             map[string]string    `json:"extraEnv,omitempty"`
}

func FromProviderRequest(req provider.Request) StartRequest {
	return StartRequest{
		RunID:                req.RunID,
		ThreadID:             req.ThreadID,
		Cwd:                  req.Cwd,
		Prompt:               req.Prompt,
		ProviderInstanceID:   req.ProviderInstanceID,
		Model:                req.Model,
		RuntimeMode:          req.RuntimeMode,
		InteractionMode:      req.InteractionMode,
		Attachments:          req.Attachments,
		Context:              req.Context,
		Options:              req.Options,
		Instance:             req.Instance,
		ResumeID:             req.ResumeID,
		FreshContext:         req.FreshContext,
		Fork:                 req.Fork,
		MCPServers:           req.MCPServers,
		HostInstructions:     req.HostInstructions,
		LastInstructionsHash: req.LastInstructionsHash,
		ExtraEnv:             req.ExtraEnv,
	}
}

func (r StartRequest) ToProviderRequest() provider.Request {
	return provider.Request{
		RunID:                r.RunID,
		ThreadID:             r.ThreadID,
		Cwd:                  r.Cwd,
		Prompt:               r.Prompt,
		ProviderInstanceID:   r.ProviderInstanceID,
		Model:                r.Model,
		RuntimeMode:          r.RuntimeMode,
		InteractionMode:      r.InteractionMode,
		Attachments:          r.Attachments,
		Context:              r.Context,
		Options:              r.Options,
		Instance:             r.Instance,
		ResumeID:             r.ResumeID,
		FreshContext:         r.FreshContext,
		Fork:                 r.Fork,
		MCPServers:           r.MCPServers,
		HostInstructions:     r.HostInstructions,
		LastInstructionsHash: r.LastInstructionsHash,
		ExtraEnv:             r.ExtraEnv,
	}
}

type SteerPayload struct {
	RunID              string `json:"runId"`
	ThreadID           string `json:"threadId"`
	ProviderInstanceID string `json:"providerInstanceId"`
	Prompt             string `json:"prompt"`
	Context            any    `json:"context,omitempty"`
	Attachments        []any  `json:"attachments,omitempty"`
}

type SequencedEvent struct {
	Seq   int64          `json:"seq"`
	Event provider.Event `json:"event"`
}

type runnerCommand struct {
	EffectID  string         `json:"effectId,omitempty"`
	Type      string         `json:"type"`
	Start     *StartRequest  `json:"start,omitempty"`
	AfterSeq  int64          `json:"afterSeq,omitempty"`
	Seq       int64          `json:"seq,omitempty"`
	RunID     string         `json:"runId,omitempty"`
	RequestID string         `json:"requestId,omitempty"`
	Result    map[string]any `json:"result,omitempty"`
	Steer     *SteerPayload  `json:"steer,omitempty"`
	TargetID  string         `json:"targetId,omitempty"`
}

type runnerFrame struct {
	Type         string         `json:"type"`
	OK           bool           `json:"ok,omitempty"`
	Seq          int64          `json:"seq,omitempty"`
	Event        provider.Event `json:"event,omitempty"`
	Error        string         `json:"error,omitempty"`
	NotDelivered bool           `json:"notDelivered,omitempty"`
	Cancelled    bool           `json:"cancelled,omitempty"`
	RunID        string         `json:"runId,omitempty"`
	Done         bool           `json:"done,omitempty"`
	LastSeq      int64          `json:"lastSeq,omitempty"`
	RunnerPID    int            `json:"runnerPid,omitempty"`
}
