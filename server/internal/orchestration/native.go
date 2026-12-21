package orchestration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"t3lite.local/server/internal/store"
)

func nativeImportID(projectID, instanceID, sessionID string) string {
	digest := sha256.Sum256([]byte(projectID + "\x00" + instanceID + "\x00" + sessionID))
	return "native-import:" + hex.EncodeToString(digest[:])
}
func nativeImportPath(path string) string {
	if path == "" {
		return ""
	}
	path = filepath.Clean(path)
	if canonical, err := filepath.EvalSymlinks(path); err == nil {
		return canonical
	}
	return path
}
func nativeImportDate(value any) (string, error) {
	parsed, err := time.Parse(time.RFC3339Nano, Text(value))
	if err != nil {
		return "", errors.New("native history contains an invalid date")
	}
	return parsed.UTC().Format(time.RFC3339Nano), nil
}
func nativeImportSource(history Object) (Object, error) {
	source := Obj(history["source"])
	if Text(source["providerInstanceId"]) != Text(history["providerInstanceId"]) || Text(source["providerSessionId"]) != Text(history["sessionId"]) || Text(source["provider"]) != Text(history["provider"]) || Text(source["filePath"]) == "" {
		return nil, errors.New("native history source does not match its provider identity")
	}
	for _, key := range []string{"size", "mtimeMs", "device", "inode", "birthtimeMs"} {
		if _, ok := source[key]; !ok {
			return nil, fmt.Errorf("native history source is missing %s", key)
		}
	}
	out := Object{}
	for _, key := range []string{"provider", "providerInstanceId", "providerSessionId", "filePath", "size", "mtimeMs", "device", "inode", "birthtimeMs"} {
		out[key] = source[key]
	}
	return out, nil
}

// ImportNative accepts the JSON encoding of provider.NativeHistory. The caller
// owns reading native files. This transaction authorizes the project path again,
// preserves every user/assistant text/date and never overwrites an existing app
// thread. Native tools, reasoning and run statuses are not invented from text.
func (e *Engine) ImportNative(ctx context.Context, projectID string, history map[string]any) (bool, error) {
	instanceID, sessionID, driver := Text(history["providerInstanceId"]), Text(history["sessionId"]), Text(history["provider"])
	if projectID == "" || instanceID == "" || sessionID == "" {
		return false, errors.New("native history project, instance and session IDs are required")
	}
	switch driver {
	case "codex", "claudeAgent", "pi":
	default:
		return false, errors.New("native history has an unknown provider")
	}
	cwd := Text(history["cwd"])
	if !filepath.IsAbs(cwd) {
		return false, errors.New("native history cwd must be absolute")
	}
	cwd = nativeImportPath(cwd)
	source, err := nativeImportSource(history)
	if err != nil {
		return false, err
	}
	createdAt, err := nativeImportDate(history["createdAt"])
	if err != nil {
		return false, err
	}
	updatedAt, err := nativeImportDate(history["updatedAt"])
	if err != nil {
		return false, err
	}
	if parseTime(updatedAt).Before(parseTime(createdAt)) {
		return false, errors.New("native history update predates creation")
	}
	messages := Arr(history["messages"])
	if len(messages) == 0 {
		return false, errors.New("native history contains no importable user or assistant messages")
	}
	for _, value := range messages {
		message := Obj(value)
		role := Text(message["role"])
		if role != "user" && role != "assistant" {
			return false, errors.New("native history contains an unsupported message role")
		}
		if _, ok := message["text"].(string); !ok {
			return false, errors.New("native history message text must be a string")
		}
		if _, err = nativeImportDate(message["createdAt"]); err != nil {
			return false, err
		}
	}
	threadID := nativeImportID(projectID, instanceID, sessionID)
	result, err := e.Store.Update(ctx, "", nil, func(tx *store.Tx) (any, error) {
		project, err := tx.Get("project", projectID)
		if err != nil || project["deletedAt"] != nil {
			return false, errors.New("native history project does not exist")
		}
		root := nativeImportPath(Text(project["workspaceRoot"]))
		authorized := cwd == root
		if !authorized {
			threads, err := tx.List("thread")
			if err != nil {
				return false, err
			}
			for _, projection := range threads {
				thread := Obj(projection["thread"])
				path := Text(thread["worktreePath"])
				if thread["projectId"] == projectID && thread["deletedAt"] == nil && path != "" && nativeImportPath(path) == cwd {
					authorized = true
					break
				}
			}
		}
		if !authorized {
			return false, errors.New("native history cwd is outside this project's root and known worktrees")
		}
		if _, err = tx.Get("thread", threadID); err == nil {
			return false, nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return false, err
		}
		title := strings.TrimSpace(Text(history["title"]))
		if title == "" {
			title = sessionID
		}
		model := strings.TrimSpace(Text(history["model"]))
		if model == "" {
			selection := Obj(project["defaultModelSelection"])
			if selection["instanceId"] == instanceID {
				model = Text(selection["model"])
			}
			if model == "" {
				model = "default"
			}
		}
		providerThreadID := "provider-thread:" + threadID
		var worktree any
		if cwd != root {
			worktree = cwd
		}
		thread := Object{"id": threadID, "projectId": projectID, "title": title, "providerInstanceId": instanceID, "modelSelection": Object{"instanceId": instanceID, "model": model}, "runtimeMode": "approval-required", "interactionMode": "default", "branch": nil, "worktreePath": worktree, "activeProviderThreadId": providerThreadID, "historyOrigin": "native", "lineage": Object{"parentThreadId": nil, "relationshipToParent": nil, "rootThreadId": threadID}, "forkedFrom": nil, "createdAt": createdAt, "updatedAt": updatedAt, "archivedAt": nil, "settledOverride": nil, "settledAt": nil, "lastVisitedAt": nil, "deletedAt": nil, "createdBy": "system", "creationSource": "server", "pullRequests": []any{}}
		projection := Object{"thread": thread, "updatedAt": updatedAt, "nativeResumeId": sessionID, "nativeResumeInstance": instanceID, "nativeImportSources": []any{source}, "nativeHistoryOmittedMessageCount": history["omittedMessageCount"]}
		for _, key := range projectionKeys {
			projection[key] = []any{}
		}
		providerThread := Object{"id": providerThreadID, "driver": driver, "providerInstanceId": instanceID, "providerSessionId": nil, "appThreadId": threadID, "ownerNodeId": nil, "nativeThreadRef": Object{"driver": driver, "nativeId": sessionID, "strength": "strong"}, "nativeConversationHeadRef": nil, "status": "not_loaded", "firstRunOrdinal": nil, "lastRunOrdinal": nil, "handoffIds": []any{}, "forkedFrom": nil, "pendingBackgroundTasks": []any{}, "contextUsage": nil, "nativeMetadata": nil, "goal": nil, "createdAt": createdAt, "updatedAt": updatedAt}
		projection["providerThreads"] = []any{providerThread}
		emitAt := func(kind string, payload Object, at string) error {
			_, err := tx.Emit(threadID, "domain", Object{"id": ID(), "threadId": threadID, "occurredAt": at, "type": kind, "payload": payload})
			return err
		}
		if err = emitAt("thread.created", thread, createdAt); err != nil {
			return false, err
		}
		if err = emitAt("provider-thread.updated", providerThread, updatedAt); err != nil {
			return false, err
		}
		for index, value := range messages {
			imported := Obj(value)
			at, _ := nativeImportDate(imported["createdAt"])
			role := Text(imported["role"])
			messageID := fmt.Sprintf("%s:message:%06d", threadID, index)
			itemID := fmt.Sprintf("%s:item:%06d", threadID, index)
			actor := "user"
			if role == "assistant" {
				actor = "agent"
			}
			message := Object{"id": messageID, "threadId": threadID, "runId": nil, "nodeId": nil, "role": role, "text": imported["text"], "attachments": []any{}, "streaming": false, "createdAt": at, "updatedAt": at, "createdBy": actor, "creationSource": "provider"}
			projection["messages"] = append(Arr(projection["messages"]), message)
			kind := "user_message"
			if role == "assistant" {
				kind = "assistant_message"
			}
			item := Object{"id": itemID, "threadId": threadID, "runId": nil, "nodeId": nil, "providerThreadId": providerThreadID, "providerTurnId": nil, "nativeItemRef": nil, "parentItemId": nil, "ordinal": index, "status": "completed", "title": nil, "startedAt": at, "completedAt": at, "updatedAt": at, "type": kind, "messageId": messageID, "text": imported["text"], "streaming": false}
			if role == "user" {
				item["createdBy"] = "user"
				item["creationSource"] = "provider"
				item["inputIntent"] = "turn_start"
				item["attachments"] = []any{}
			}
			projection["turnItems"] = append(Arr(projection["turnItems"]), item)
			projection["visibleTurnItems"] = append(Arr(projection["visibleTurnItems"]), Object{"position": index, "visibility": "local", "sourceThreadId": threadID, "sourceItemId": itemID, "item": item})
			if err = emitAt("message.updated", message, at); err != nil {
				return false, err
			}
			if err = emitAt("turn-item.updated", item, at); err != nil {
				return false, err
			}
		}
		if err = tx.Put("thread", threadID, projection); err != nil {
			return false, err
		}
		return true, nil
	})
	if err != nil {
		return false, err
	}
	imported, _ := result.(bool)
	return imported, nil
}

// NativeImports returns source fingerprints with their app thread IDs. It reads
// only this Go store; it never opens or enumerates provider history directories.
func (e *Engine) NativeImports(ctx context.Context, projectID string) ([]map[string]any, error) {
	result := []map[string]any{}
	err := e.Store.View(ctx, func(tx *store.Tx) error {
		project, err := tx.Get("project", projectID)
		if err != nil || project["deletedAt"] != nil {
			return errors.New("native history project does not exist")
		}
		threads, err := tx.List("thread")
		if err != nil {
			return err
		}
		for _, projection := range threads {
			thread := Obj(projection["thread"])
			if thread["projectId"] != projectID {
				continue
			}
			for _, value := range Arr(projection["nativeImportSources"]) {
				source := Object{}
				for key, value := range Obj(value) {
					source[key] = value
				}
				source["threadId"] = thread["id"]
				result = append(result, source)
			}
		}
		return nil
	})
	return result, err
}
