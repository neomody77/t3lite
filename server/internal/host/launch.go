package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"

	"t3lite.local/server/internal/orchestration"
)

func (s *Server) launchThread(ctx context.Context, input Object) (any, error) {
	strategy := orchestration.Obj(input["workspaceStrategy"])
	strategyType := orchestration.Text(strategy["type"])
	if strategyType == "worktree" || (strategyType == "root" && orchestration.Text(strategy["branch"]) != "") || strategy["startFromOrigin"] == true {
		return nil, errGitDisabled
	}
	if strategyType != "root" && strategyType != "existing_worktree" {
		return nil, errors.New("invalid workspace strategy")
	}
	commandID := orchestration.Text(input["commandId"])
	if commandID == "" {
		return nil, errors.New("commandId is required")
	}
	hash := sha256.Sum256([]byte(commandID))
	key := hex.EncodeToString(hash[:])
	threadID := orchestration.Text(input["threadId"])
	if threadID == "" {
		threadID = "thread:" + key
	}
	var worktree, branch any
	if strategyType == "existing_worktree" {
		// Legacy branch is display metadata for an existing directory, never a checkout request.
		if name := orchestration.Text(strategy["branch"]); name != "" {
			branch = name
		}
		path, err := existingWorkspaceDirectory(orchestration.Text(strategy["worktreePath"]))
		if err != nil {
			return nil, err
		}
		worktree = path
	}
	cmd := Object{"type": "thread.create", "commandId": commandID, "threadId": threadID, "projectId": input["projectId"], "title": input["title"], "modelSelection": input["modelSelection"], "runtimeMode": input["runtimeMode"], "interactionMode": input["interactionMode"], "branch": branch, "worktreePath": worktree, "createdBy": "user", "creationSource": "web", "titleRenamed": true}
	if c, ok := input["creationSource"]; ok {
		cmd["creationSource"] = c
	}
	if m, ok := input["initialMessage"]; ok {
		message := maps.Clone(orchestration.Obj(m))
		if orchestration.Text(message["messageId"]) == "" {
			message["messageId"] = "message:" + key
		}
		cmd["initialMessage"] = message
	}
	result, err := s.Engine.LaunchThread(ctx, cmd, input["reuseExistingThread"] == true)
	if err != nil {
		return nil, err
	}
	detail, err := s.Engine.GetThread(ctx, threadID)
	if err != nil {
		return nil, err
	}
	return Object{"threadId": threadID, "projection": orchestration.ProjectThreadProjectionForWire(orchestration.Obj(detail["projection"])), "resumed": orchestration.Obj(result)["resumed"] == true, "sequence": orchestration.Obj(result)["sequence"]}, nil
}
