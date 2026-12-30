package host

import (
	"strings"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/orchestration"
)

func containsReference(v any) bool {
	switch value := v.(type) {
	case map[string]any:
		provider, _ := value["provider"].(string)
		reference, _ := value["reference"].(string)
		if provider != "" && reference != "" && len(provider) <= 64 && len(reference) <= 1024 && !strings.ContainsAny(reference, "\r\n") {
			return true
		}
		for _, x := range value {
			if containsReference(x) {
				return true
			}
		}
	case []any:
		for _, x := range value {
			if containsReference(x) {
				return true
			}
		}
	}
	return false
}
func appendScope(scopes []string, scope string) []string {
	for _, v := range scopes {
		if v == scope {
			return scopes
		}
	}
	return append(scopes, scope)
}
func settingsScopes(patch Object, mutation bool) []string {
	settings, providers, access, scripts := false, false, false, false
	for key, v := range patch {
		switch key {
		case "requireConnectDeviceApproval", "enablePreviewTunnel":
			access = true
		case "providers", "providerInstances", "usageLimitSources", "textGenerators", "secretProviders":
			providers = true
		default:
			settings = true
		}
		if key == "defaultProjectScripts" {
			scripts = true
		}
		if key == "projectScriptOverrides" {
			for _, list := range orchestration.Obj(v) {
				if list != nil {
					scripts = true
				}
			}
		}
		if key == "projectSettingsOverrides" {
			for _, override := range orchestration.Obj(v) {
				if _, present := orchestration.Obj(override)["defaultProjectScripts"]; present {
					scripts = true
				}
			}
		}
	}
	if containsReference(patch) {
		providers = true
	}
	for _, v := range orchestration.Obj(patch["secretProviders"]) {
		if v == nil {
			settings = true
		}
	}
	scopes := []string{}
	if settings || (!providers && !access && (!mutation || len(patch) > 0)) {
		scopes = append(scopes, "settings:write")
	}
	if providers || mutation {
		scopes = append(scopes, "providers:manage")
	}
	if access {
		scopes = append(scopes, "access:write")
	}
	if scripts {
		scopes = append(scopes, "orchestration:operate")
	}
	return scopes
}
func (s *Server) requiredScopes(method string, p Object) []string {
	scopes := []string{s.Config.RPCScopes[method]}
	switch method {
	case "diagnostics.uploadSendLog":
		scopes = []string{"orchestration:read"}
	case "server.retryResourceTelemetry":
		scopes = []string{"environment:maintain", "diagnostics:read"}
	case "assets.createUrl":
		resource := orchestration.Obj(p["resource"])
		tag := orchestration.Text(resource["_tag"])
		if tag == "workspace-file" || tag == "media-file" || tag == "draft-workspace-file" || (tag == "native-app-icon" && orchestration.Obj(resource["app"])["_tag"] == "app-path") {
			scopes = []string{"filesystem:read"}
		}
	case "server.updateSettings":
		scopes = settingsScopes(orchestration.Obj(p["patch"]), p["providerInstanceMutation"] != nil)
	case "server.renameThreadLabel":
		scopes = []string{"settings:write", "orchestration:operate"}
	case "device.simlockIdentity", "device.easAccount", "server.listTextGeneratorModels":
		if containsReference(p) {
			scopes = []string{"settings:write", "providers:manage"}
		}
	case "secrets.answerRequest":
		if orchestration.Obj(p["answer"])["type"] == "reference" {
			scopes = []string{"orchestration:operate", "providers:manage"}
		}
	case "projects.mutate":
		scopes = []string{"orchestration:operate"}
		if p["type"] != "project.delete" {
			if scripts, ok := p["scripts"]; ok {
				for _, scope := range settingsScopes(Object{"defaultProjectScripts": scripts}, false) {
					scopes = appendScope(scopes, scope)
				}
			}
		}
	case "git.preparePullRequestThread":
		if p["mode"] == "worktree" && p["threadId"] != nil {
			scopes = []string{"source-control:write", "orchestration:operate"}
		}
	case "git.runStackedAction":
		if p["threadId"] != nil && (p["action"] == "create_pr" || p["action"] == "commit_push_pr") {
			scopes = []string{"source-control:write", "orchestration:read"}
		}
	case "peerLinks.pairLink":
		scopes = []string{"access:write", "orchestration:read"}
		switch p["access"] {
		case "approval-required", "auto-accept-edits", "auto":
			scopes = append(scopes, "orchestration:operate")
		case "full-access":
			scopes = append(scopes, "orchestration:operate", "settings:write", "source-control:write")
		}
	case "guestShare.create":
		scopes = []string{"access:write", "orchestration:read"}
	case "device.list":
		if orchestration.Text(p["retryHostId"]) != "" || p["updateTool"] == true {
			scopes = []string{"orchestration:operate"}
		}
	}
	var message Object
	if method == "orchestration.launchThread" {
		message = orchestration.Obj(p["initialMessage"])
	} else if method == "orchestration.dispatchCommand" {
		switch p["type"] {
		case "thread.fork", "thread.merge_back":
			scopes = appendScope(scopes, "orchestration:read")
		case "message.dispatch":
			message = p
		case "queued-run.edit":
			if _, present := p["attachments"]; present {
				message = p
			}
		case "delegated_task.request":
			message = Object{"text": p["task"], "attachments": []any{}}
		}
	}
	if len(message) > 0 && len(orchestration.Arr(message["attachments"])) == 0 && strings.EqualFold(strings.TrimSpace(orchestration.Text(message["text"])), "/logout") {
		scopes = appendScope(scopes, "providers:manage")
	}
	return scopes
}
func (s *Server) guardPayload(session *auth.Session, method string, p Object) error {
	return s.Auth.CheckSession(session, s.requiredScopes(method, p)...)
}
