package orchestration

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"t3lite.local/server/internal/provider/drivers"
	"t3lite.local/server/internal/store"
)

type CoreCommandError struct {
	CommandID, CommandType, Message string
	Cause                           error
}

func (e *CoreCommandError) Error() string { return e.Message }
func (e *CoreCommandError) Unwrap() error { return e.Cause }
func (e *CoreCommandError) Wire() map[string]any {
	return Object{"_tag": "OrchestrationV2DispatchCommandError", "commandId": e.CommandID, "commandType": e.CommandType, "message": e.Message}
}
func isCoreCommand(kind string) bool {
	switch kind {
	case "thread.auto-settle", "provider-session.detach", "queued-run.start", "queued-run.reorder", "queued-run.edit", "thread.user-input.dismiss", "provider.switch", "thread.model-selection.set":
		return true
	}
	return false
}
func coreCommandError(cmd Object, err error) error {
	if err == nil || !isCoreCommand(Text(cmd["type"])) {
		return err
	}
	var existing *CoreCommandError
	if errors.As(err, &existing) {
		return err
	}
	return &CoreCommandError{CommandID: Text(cmd["commandId"]), CommandType: Text(cmd["type"]), Message: err.Error(), Cause: err}
}
func activeCoreRun(p Object) Object {
	var latest Object
	for _, value := range Arr(p["runs"]) {
		run := Obj(value)
		if run["status"] != "queued" && isLive(Text(run["status"])) && (latest == nil || integer(run["ordinal"]) > integer(latest["ordinal"])) {
			latest = run
		}
	}
	return latest
}
func coreLatestExecuted(p Object, instanceID string) Object {
	var latest Object
	for _, value := range Arr(p["runs"]) {
		run := Obj(value)
		if run["status"] == "queued" || run["status"] == "cancelled" && run["startedAt"] == nil || instanceID != "" && run["providerInstanceId"] != instanceID {
			continue
		}
		if latest == nil {
			latest = run
			continue
		}
		end, previous := parseTime(run["completedAt"]), parseTime(latest["completedAt"])
		if end.IsZero() && !previous.IsZero() || end.IsZero() == previous.IsZero() && (end.After(previous) || end.Equal(previous) && integer(run["ordinal"]) > integer(latest["ordinal"])) {
			latest = run
		}
	}
	return latest
}
func coreUsageHolds(p Object, instanceID string) bool {
	limited := coreLatestExecuted(p, instanceID)
	latest := coreLatestExecuted(p, "")
	if limited == nil || limited["status"] != "failed" || latest == nil || latest["id"] != limited["id"] {
		return false
	}
	failure := latestRootFailure(p, limited)
	if failure["class"] != "usage_limit" {
		return false
	}
	var session Object
	for _, value := range Arr(p["providerSessions"]) {
		candidate := Obj(value)
		if candidate["providerInstanceId"] == instanceID && (session == nil || parseTime(candidate["updatedAt"]).After(parseTime(session["updatedAt"]))) {
			session = candidate
		}
	}
	return session == nil || session["lastError"] == nil || session["lastError"] == failure["message"]
}
func latestRootFailure(p, limited Object) Object {
	var failureItem Object
	for _, value := range Arr(p["turnItems"]) {
		item := Obj(value)
		if item["type"] != "error" || item["runId"] != limited["id"] || item["nodeId"] != limited["rootNodeId"] {
			continue
		}
		if failureItem == nil || parseTime(item["updatedAt"]).After(parseTime(failureItem["updatedAt"])) || parseTime(item["updatedAt"]).Equal(parseTime(failureItem["updatedAt"])) && integer(item["ordinal"]) > integer(failureItem["ordinal"]) {
			failureItem = item
		}
	}
	return Obj(failureItem["failure"])
}
func automaticCoreCompletion(p, run Object) bool {
	return find(p, "messages", Text(run["userMessageId"]))["delegatedCompletion"] != nil
}
func coreQueueOrder(p Object) []Object {
	queued := []Object{}
	for _, value := range Arr(p["runs"]) {
		run := Obj(value)
		if run["status"] == "queued" {
			queued = append(queued, run)
		}
	}
	sort.SliceStable(queued, func(i, j int) bool {
		left, right := integer(queued[i]["queuePosition"]), integer(queued[j]["queuePosition"])
		if left == 0 {
			left = integer(queued[i]["ordinal"])
		}
		if right == 0 {
			right = integer(queued[j]["ordinal"])
		}
		if left == right {
			return integer(queued[i]["ordinal"]) < integer(queued[j]["ordinal"])
		}
		return left < right
	})
	automatic, manual := []Object{}, []Object{}
	for _, run := range queued {
		if automaticCoreCompletion(p, run) {
			automatic = append(automatic, run)
		} else {
			manual = append(manual, run)
		}
	}
	ordered := []Object{}
	for len(automatic) > 0 && len(manual) > 0 {
		if parseTime(automatic[0]["requestedAt"]).UnixMilli() <= parseTime(manual[0]["requestedAt"]).UnixMilli() {
			ordered = append(ordered, automatic[0])
			automatic = automatic[1:]
		} else {
			ordered = append(ordered, manual[0])
			manual = manual[1:]
		}
	}
	return append(append(ordered, automatic...), manual...)
}
func nextCoreQueuedRun(p Object) Object {
	if selected := find(p, "runs", Text(p["preferredQueuedRunId"])); selected != nil && selected["status"] == "queued" && selected["queueHeld"] != true {
		return selected
	}
	for _, run := range coreQueueOrder(p) {
		if run["queueHeld"] != true {
			return run
		}
	}
	return nil
}
func coreQueuedUser(p Object, id string) (Object, Object, error) {
	run := find(p, "runs", id)
	if run == nil || run["status"] != "queued" {
		return nil, nil, fmt.Errorf("Run %s is not queued.", id)
	}
	message := find(p, "messages", Text(run["userMessageId"]))
	if message == nil {
		return nil, nil, errors.New("Queued run has no user message.")
	}
	if message["delegatedCompletion"] != nil || message["notification"] != nil {
		return nil, nil, errors.New("Automatic completion deliveries cannot be edited or reordered.")
	}
	return run, message, nil
}
func coreQueuePositions(tx *store.Tx, p Object, ordered []Object) error {
	threadID := Text(Obj(p["thread"])["id"])
	for index, run := range ordered {
		position := index + 1
		if integer(run["queuePosition"]) == position {
			continue
		}
		run["queuePosition"] = position
		if err := emit(tx, threadID, "run.updated", run); err != nil {
			return err
		}
	}
	return nil
}
func (e *Engine) dispatchCoreCommand(tx *store.Tx, p, cmd Object) error {
	switch Text(cmd["type"]) {
	case "thread.auto-settle":
		return e.coreAutoSettle(tx, p, cmd)
	case "provider-session.detach":
		return e.coreDetach(tx, p, cmd)
	case "queued-run.start":
		return e.coreQueueStart(tx, p, cmd)
	case "queued-run.reorder":
		return e.coreQueueReorder(tx, p, cmd)
	case "queued-run.edit":
		return e.coreQueueEdit(tx, p, cmd)
	case "thread.user-input.dismiss":
		return e.coreDismiss(tx, p, cmd)
	case "provider.switch", "thread.model-selection.set":
		return e.coreSwitch(tx, p, cmd)
	}
	return errors.New("unknown retained core command")
}
func (e *Engine) coreQueueStart(tx *store.Tx, p, cmd Object) error {
	thread := Obj(p["thread"])
	if thread["archivedAt"] != nil {
		return errors.New("Thread is not active.")
	}
	if activeCoreRun(p) != nil {
		return errors.New("A queued user message can only be sent now while the thread is stopped.")
	}
	selected, _, err := coreQueuedUser(p, Text(cmd["runId"]))
	if err != nil {
		return err
	}
	if coreUsageHolds(p, queuedInstance(p, selected)) {
		return errors.New("Continue the limited thread before resuming its queue.")
	}
	p["preferredQueuedRunId"] = selected["id"]
	ordered := []Object{selected}
	for _, run := range coreQueueOrder(p) {
		if run["id"] != selected["id"] {
			ordered = append(ordered, run)
		}
	}
	if err = updateQueueHold(tx, p, selected, false); err != nil {
		return err
	}
	return coreQueuePositions(tx, p, ordered)
}
func (e *Engine) coreQueueReorder(tx *store.Tx, p, cmd Object) error {
	moving, _, err := coreQueuedUser(p, Text(cmd["runId"]))
	if err != nil {
		return err
	}
	ordered := coreQueueOrder(p)
	automatic, manual := []Object{}, []Object{}
	for _, run := range ordered {
		if automaticCoreCompletion(p, run) {
			automatic = append(automatic, run)
			if run["id"] == cmd["beforeRunId"] {
				return errors.New("Queued messages cannot be reordered ahead of automatic completion delivery.")
			}
		} else if run["id"] != moving["id"] {
			manual = append(manual, run)
		}
	}
	index := len(manual)
	if cmd["beforeRunId"] != nil {
		index = -1
		for i, run := range manual {
			if run["id"] == cmd["beforeRunId"] {
				index = i
				break
			}
		}
		if index < 0 {
			return errors.New("Queue target is not queued.")
		}
	}
	reordered := append([]Object{}, automatic...)
	reordered = append(reordered, manual[:index]...)
	reordered = append(reordered, moving)
	reordered = append(reordered, manual[index:]...)
	return coreQueuePositions(tx, p, reordered)
}
func (e *Engine) coreQueueEdit(tx *store.Tx, p, cmd Object) error {
	if strings.TrimSpace(Text(cmd["text"])) == "" {
		return errors.New("Queued run cannot be edited to an empty message.")
	}
	run, message, err := coreQueuedUser(p, Text(cmd["runId"]))
	if err != nil {
		return err
	}
	if Obj(cmd["context"])["guest"] != nil || cmd["guestMessageId"] != nil {
		return errors.New("guest messages require a pending guest submission")
	}
	if Obj(message["context"])["guest"] != nil {
		return errors.New("A guest's message cannot be edited. Cancel it instead.")
	}
	attachments := Arr(message["attachments"])
	if value, ok := cmd["attachments"]; ok {
		attachments = Arr(value)
	}
	if run["outputSchema"] != nil && len(attachments) == 0 {
		command := strings.ToLower(strings.TrimSpace(Text(cmd["text"])))
		if command == "/compact" || command == "/logout" || command == "/goal" || strings.HasPrefix(command, "/goal ") {
			return errors.New("A command cannot be asked for a result. Ask for it in a message.")
		}
	}
	threadID := Text(Obj(p["thread"])["id"])
	if selection, ok := cmd["modelSelection"]; ok {
		if err = e.validateCoreSelection(Obj(selection)); err != nil {
			return err
		}
		run["modelSelection"] = selection
		run["providerInstanceId"] = Obj(selection)["instanceId"]
		delete(message, "followsThreadSelection")
		if err = emit(tx, threadID, "run.updated", run); err != nil {
			return err
		}
	}
	if run["steerWhenReadyRunId"] != nil && len(attachments) == 0 && slashCommand.MatchString(strings.TrimSpace(Text(cmd["text"]))) {
		delete(run, "steerWhenReadyRunId")
		run["queueHeld"] = true
		if err = emit(tx, threadID, "run.updated", run); err != nil {
			return err
		}
	}
	message["text"] = cmd["text"]
	message["updatedAt"] = Now()
	if _, ok := cmd["attachments"]; ok {
		message["attachments"] = attachments
	}
	if context, ok := cmd["context"]; ok {
		message["context"] = context
	}
	if err = emit(tx, threadID, "message.updated", message); err != nil {
		return err
	}
	for _, value := range Arr(p["turnItems"]) {
		item := Obj(value)
		if item["type"] != "user_message" || item["messageId"] != message["id"] {
			continue
		}
		copyFields(item, message, "text", "attachments", "context", "updatedAt")
		if err = putItem(tx, p, item); err != nil {
			return err
		}
	}
	return nil
}
func (e *Engine) coreDismiss(tx *store.Tx, p, cmd Object) error {
	request := find(p, "runtimeRequests", Text(cmd["requestId"]))
	if request == nil || request["status"] != "pending" {
		return errors.New("This question has already been answered.")
	}
	if request["kind"] != "user_input" || Obj(request["responseCapability"])["type"] != "message" {
		return errors.New("This question needs an answer. Answer it or stop the turn.")
	}
	request["status"] = "resolved"
	request["decision"] = "cancel"
	request["resolvedAt"] = Now()
	threadID := Text(Obj(p["thread"])["id"])
	if err := emit(tx, threadID, "runtime-request.updated", request); err != nil {
		return err
	}
	if node := find(p, "nodes", Text(request["nodeId"])); node != nil {
		node["status"] = "cancelled"
		node["completedAt"] = Now()
		if err := emit(tx, threadID, "node.updated", node); err != nil {
			return err
		}
	}
	for _, value := range Arr(p["turnItems"]) {
		item := Obj(value)
		if item["requestId"] == request["id"] {
			item["status"] = "cancelled"
			item["completedAt"] = Now()
			item["updatedAt"] = Now()
			if err := putItem(tx, p, item); err != nil {
				return err
			}
		}
	}
	// Message-mode questions have no native callback. A live callback is explicitly
	// rejected above rather than being answered with an invented empty response.
	return nil
}
func (e *Engine) validateCoreSelection(selection Object) error {
	id, model := Text(selection["instanceId"]), Text(selection["model"])
	if id == "" || strings.TrimSpace(model) == "" {
		return errors.New("A valid model selection is required.")
	}
	instance := Obj(Obj(e.Settings()["providerInstances"])[id])
	// Only the two default-enabled instances may be implicit.
	if len(instance) == 0 && id != "codex" && id != "claudeAgent" {
		return errors.New("The target provider instance is unavailable.")
	}
	if instance["enabled"] == false || Obj(instance["config"])["enabled"] == false {
		return errors.New("The target provider instance is unavailable.")
	}
	driver := Text(instance["driver"])
	if driver == "" {
		driver = id
	}
	if !drivers.SupportsExecution(driver) {
		return errors.New("The target provider driver is unsupported.")
	}
	return nil
}
func (e *Engine) validateSwitchTarget(thread, selection Object) error {
	if err := e.validateCoreSelection(selection); err != nil {
		return err
	}
	project := Obj(Obj(e.Settings()["projectSettingsOverrides"])[Text(thread["projectId"])])
	if Obj(Obj(project["providerInstances"])[Text(selection["instanceId"])])["enabled"] == false {
		return errors.New("The target provider is disabled for this project.")
	}
	return nil
}
func sameCoreSelection(left, right Object) bool {
	canonical := func(selection Object) []byte {
		options := Object{}
		for _, value := range Arr(selection["options"]) {
			option := Obj(value)
			options[Text(option["id"])] = option["value"]
		}
		out, _ := json.Marshal(Object{"instanceId": selection["instanceId"], "model": selection["model"], "options": options})
		return out
	}
	return string(canonical(left)) == string(canonical(right))
}
func (e *Engine) coreSwitch(tx *store.Tx, p, cmd Object) error {
	selection := Obj(cmd["modelSelection"])
	if err := e.validateSwitchTarget(Obj(p["thread"]), selection); err != nil {
		return err
	}
	thread := Obj(p["thread"])
	oldID, targetID := Text(thread["providerInstanceId"]), Text(selection["instanceId"])
	// Same-instance model and option changes apply on the next turn.
	if oldID != targetID {
		if activeCoreRun(p) != nil {
			return errors.New("Finish or stop the active run before switching provider selection.")
		}
		if pendingRequest(p) {
			return errors.New("Resolve the pending request before switching providers.")
		}
		// The worker may apply the selection pinned to the queued message it is
		// starting. A standalone switch must never silently reroute held inputs.
		if cmd["type"] == "provider.switch" || cmd["type"] == "thread.model-selection.set" {
			for _, entry := range Arr(p["runs"]) {
				if queued := Obj(entry); queued["status"] == "queued" && queuedInstance(p, queued) != targetID {
					return errors.New("Send or remove queued messages for other providers before switching providers.")
				}
			}
		}
		for _, value := range Arr(p["providerSessions"]) {
			session := Obj(value)
			if session["providerInstanceId"] == targetID || session["status"] == "stopped" || session["status"] == "error" {
				continue
			}
			for _, value := range Arr(p["providerThreads"]) {
				binding := Obj(value)
				if binding["providerSessionId"] == session["id"] && len(Arr(binding["pendingBackgroundTasks"])) > 0 {
					return errors.New("The current session is still running background agents or commands, and this change would end them. Wait for them to finish, or press Stop, then try again.")
				}
			}
			if err := e.detachCoreSession(tx, p, session, Text(cmd["commandId"])); err != nil {
				return err
			}
		}
		driver := Text(Obj(Obj(e.Settings()["providerInstances"])[targetID])["driver"])
		if driver == "" {
			driver = targetID
		}
		if err := switchConversation(p, oldID, targetID, driver); err != nil {
			return err
		}
	}
	thread["providerInstanceId"] = targetID
	thread["modelSelection"] = selection
	p["promptSuggestion"] = nil
	thread["updatedAt"] = Now()
	eventType := "thread.provider-switched"
	if cmd["type"] == "thread.model-selection.set" && oldID == targetID {
		eventType = "thread.model-selection-updated"
	}
	return emit(tx, Text(thread["id"]), eventType, thread)
}
func (e *Engine) coreDetach(tx *store.Tx, p, cmd Object) error {
	session := find(p, "providerSessions", Text(cmd["providerSessionId"]))
	if session == nil {
		return errors.New("Provider session does not belong to this thread.")
	}
	return e.detachCoreSession(tx, p, session, Text(cmd["commandId"]))
}
func (e *Engine) detachCoreSession(tx *store.Tx, p, session Object, commandID string) error {
	threadID, sessionID := Text(Obj(p["thread"])["id"]), Text(session["id"])
	targets := []any{}
	for _, value := range Arr(p["runs"]) {
		run := Obj(value)
		if "provider-session:"+Text(run["id"]) == sessionID && run["status"] != "queued" && isLive(Text(run["status"])) {
			targets = append(targets, run["id"])
			if err := e.forceSettleRun(tx, p, run, "interrupted"); err != nil {
				return err
			}
		}
	}
	session["status"] = "stopped"
	session["updatedAt"] = Now()
	for _, value := range Arr(p["providerThreads"]) {
		pt := Obj(value)
		if pt["providerSessionId"] == sessionID {
			pt["providerSessionId"] = nil
			pt["status"] = "not_loaded"
			pt["updatedAt"] = Now()
			if err := emit(tx, threadID, "provider-thread.updated", pt); err != nil {
				return err
			}
		}
	}
	if err := emit(tx, threadID, "provider-session.detached", Object{"providerSessionId": sessionID, "detachedAt": Now()}); err != nil {
		return err
	}
	return tx.Enqueue("detach:"+commandID+":"+sessionID, "detach", Object{"threadId": threadID, "providerSessionId": sessionID, "runIds": targets})
}
func (e *Engine) coreAutoSettle(tx *store.Tx, p, cmd Object) error {
	thread := Obj(p["thread"])
	snapshot, err := time.Parse(time.RFC3339Nano, Text(cmd["snapshotAt"]))
	if err != nil {
		return errors.New("Automatic settlement needs a valid snapshotAt.")
	}
	if thread["archivedAt"] != nil || thread["settledOverride"] != nil || thread["autoSettleDisabledAt"] != nil || parseTime(thread["updatedAt"]).UnixMilli() > snapshot.UnixMilli() {
		return errors.New("Thread changed before automatic settlement.")
	}
	return e.settleThread(tx, p, cmd, true)
}
func (e *Engine) settleThread(tx *store.Tx, p, cmd Object, automatic bool) error {
	thread := Obj(p["thread"])
	var err error
	if activeCoreRun(p) != nil {
		return errors.New("Thread is still running. Stop it before settling.")
	}
	latest := coreLatestExecuted(p, "")
	queued := coreQueueOrder(p)
	if automatic && latest != nil && len(queued) > 0 {
		ended := parseTime(latest["completedAt"])
		if !ended.IsZero() && time.Since(ended).Abs() < 2*time.Minute {
			return errors.New("Thread has a queued run that may still start.")
		}
	}
	for _, run := range queued {
		message := find(p, "messages", Text(run["userMessageId"]))
		if message == nil || (message["createdBy"] == "user" && message["scheduledTaskId"] == nil && message["notification"] == nil && message["delegatedCompletion"] == nil) {
			return errors.New("Thread has a queued user message. Send or remove it before settling.")
		}
	}
	for _, value := range Arr(p["runtimeRequests"]) {
		request := Obj(value)
		if request["status"] != "pending" {
			continue
		}
		if request["kind"] != "user_input" || Obj(request["responseCapability"])["type"] != "message" {
			return errors.New("Thread is waiting on an approval or live question.")
		}
	}
	for _, value := range Arr(p["turnItems"]) {
		item := Obj(value)
		if activeRetainedWork(Text(item["status"])) && (item["type"] == "command_execution" || item["type"] == "dynamic_tool" || item["type"] == "subagent" && item["origin"] != "app_owned") {
			return errors.New("Thread is still running background work.")
		}
	}
	for _, value := range Arr(p["providerThreads"]) {
		if len(Arr(Obj(value)["pendingBackgroundTasks"])) > 0 {
			return errors.New("Thread is still running background work.")
		}
	}
	for _, value := range Arr(p["runtimeRequests"]) {
		request := Obj(value)
		if request["status"] == "pending" {
			dismiss := Object{"requestId": request["id"]}
			if err = e.coreDismiss(tx, p, dismiss); err != nil {
				return err
			}
		}
	}
	for _, run := range queued {
		if err = e.forceSettleRun(tx, p, run, "cancelled"); err != nil {
			return err
		}
	}
	for _, value := range Arr(p["providerSessions"]) {
		session := Obj(value)
		if session["status"] != "stopped" && session["status"] != "error" {
			if err = e.detachCoreSession(tx, p, session, Text(cmd["commandId"])); err != nil {
				return err
			}
		}
	}
	settledAt := Now()
	if value, ok := cmd["settledAt"]; ok {
		if parseTime(value).IsZero() {
			return errors.New("Invalid settlement time.")
		}
		settledAt = Text(value)
	}
	thread["settledOverride"] = "settled"
	thread["settledAt"] = settledAt
	for _, key := range []string{"unsettledAt", "pinnedAt", "pinOrderKey", "activeOrderKey", "snoozedUntil", "snoozedAt"} {
		thread[key] = nil
	}
	if recovery := Obj(thread["limitRecovery"]); len(recovery) > 0 {
		recovery["autoResume"] = false
		recovery["snooze"] = false
	}
	thread["updatedAt"] = Now()
	return emit(tx, Text(thread["id"]), "thread.settled", thread)
}
