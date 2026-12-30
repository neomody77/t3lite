package plugins

import (
	"context"
	"time"
)

type Manifest struct {
	ID                string         `json:"id"`
	Name              string         `json:"name"`
	Version           string         `json:"version"`
	Description       string         `json:"description,omitempty"`
	AgentInstructions string         `json:"agentInstructions,omitempty"`
	Capabilities      []string       `json:"capabilities,omitempty"`
	Contributes       Contributes    `json:"contributes,omitempty"`
	Runtime           *RuntimeSpec   `json:"runtime,omitempty"`
	MCP               *MCPSpec       `json:"mcp,omitempty"`
	Skill             *SkillSpec     `json:"skill,omitempty"`
	SettingsSchema    []SettingField `json:"settingsSchema,omitempty"`
}

type SkillSpec struct {
	File    string `json:"file"`
	Summary string `json:"summary,omitempty"`
}

type SkillEntry struct {
	ID            string
	Name          string
	Summary       string
	SkillFilePath string
	PluginDir     string
	ContextFile   string
	Env           map[string]string
}

type Contributes struct {
	SidebarPages []SidebarPage `json:"sidebarPages,omitempty"`
}

type SidebarPage struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Icon  string   `json:"icon,omitempty"`
	Entry string   `json:"entry"`
	Order *float64 `json:"order,omitempty"`
}

type RuntimeSpec struct {
	Kind       string   `json:"kind"`
	Command    []string `json:"command"`
	Activation string   `json:"activation,omitempty"`
}

type MCPSpec struct {
	ServerName string   `json:"serverName,omitempty"`
	Command    []string `json:"command"`
}

type SettingField struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
	Type        string `json:"type"`
	Default     any    `json:"default,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
}

type ProjectRef struct {
	ID            string `json:"id"`
	Title         string `json:"title"`
	WorkspaceRoot string `json:"workspaceRoot"`
}

type ContextFile struct {
	PluginID  string         `json:"pluginId"`
	PluginDir string         `json:"pluginDir"`
	BaseDir   string         `json:"baseDir"`
	Config    map[string]any `json:"config"`
	Projects  []ProjectRef   `json:"projects"`
}

type MCPServerSpec struct {
	Name              string
	Command           string
	Args              []string
	Env               map[string]string
	PluginID          string
	PluginName        string
	Description       string
	AgentInstructions string
}

type Summary struct {
	ID             string         `json:"id"`
	Name           string         `json:"name"`
	Version        string         `json:"version"`
	Description    string         `json:"description,omitempty"`
	Enabled        bool           `json:"enabled"`
	Status         string         `json:"status"`
	Error          string         `json:"error,omitempty"`
	HasRuntime     bool           `json:"hasRuntime"`
	HasMCP         bool           `json:"hasMcp"`
	HasSkill       bool           `json:"hasSkill"`
	AgentMode      string         `json:"agentMode,omitempty"`
	MCPServerName  string         `json:"mcpServerName,omitempty"`
	Capabilities   []string       `json:"capabilities,omitempty"`
	SidebarPages   []SidebarPage  `json:"sidebarPages"`
	SettingsSchema []SettingField `json:"settingsSchema"`
	Config         map[string]any `json:"config"`
}

type SettingsStore interface {
	Get() map[string]any
	Update(patch map[string]any, mutation map[string]any) (map[string]any, error)
}

type MCPCallMeta struct {
	ThreadID           string
	RunID              string
	Cwd                string
	ProviderInstanceID string
	Model              string
}

type Config struct {
	BaseDir            string
	Roots              []string
	Settings           SettingsStore
	ListProjects       func(context.Context) []ProjectRef
	HostEndpoint       string
	HostToken          string
	AuditEndpoint      string
	InternalSocket     string
	HostTokenForPlugin func(pluginID string) string
	MCPProxyBinary     string
	ResolveActor       func(context.Context) AuditActor
	WatchInterval      time.Duration
}

type PluginError struct {
	PluginID string
	Message  string
}

func (e *PluginError) Error() string {
	return e.Message
}

func (e *PluginError) Wire() map[string]any {
	out := map[string]any{
		"_tag":    "PluginOperationError",
		"message": e.Message,
	}
	if e.PluginID != "" {
		out["pluginId"] = e.PluginID
	}
	return out
}

func pluginError(pluginID, message string) error {
	return &PluginError{PluginID: pluginID, Message: message}
}
