// Package disabled preserves the RPC behavior of the unavailable services wired
// into the TypeScript server. Authorization and request decoding belong to the host.
package disabled

import "sort"

const (
	pullRequestDetail = "Pull request integration is not supported by this server."
	issueDetail       = "Issue integration is not supported by this server."
	trackerDetail     = "Issue tracker integration is not supported by this server."
	signInDetail      = "Source control sign-in is not supported by this server."
	deviceDetail      = "Device control is not supported by this server."
	workflowDetail    = "Workflows are not supported by this server."
	workflowOff       = `Workflows are off on this server. Turn them on in its Settings → Labs → Workflows, or without a desktop, set "workflowsEnabled": true in userdata/settings.json in its T3 home (~/.t3 by default).`
	scheduledDetail   = "Scheduled tasks are not supported by this server."
)

// Error exposes the typed business failure for an Effect Exit cause.Fail.
// Wire deliberately contains only schema fields, not Go's error representation.
type Error struct {
	fields  map[string]any
	message string
}

func (e *Error) Error() string { return e.message }

func (e *Error) Wire() map[string]any {
	fields := make(map[string]any, len(e.fields))
	for key, value := range e.fields {
		fields[key] = value
	}
	return fields
}

func failure(tag, message string, fields map[string]any) (any, bool, error) {
	fields["_tag"] = tag
	return nil, true, &Error{fields: fields, message: message}
}

type behavior uint8

const (
	pullRequest behavior = iota
	issue
	tracker
	signIn
	signedOut
	unstarred
	device
	easAccount
	simlockIdentity
	workflow
	definition
	definitionChange
	scheduled
	void
)

// Explicit names keep live exceptions (including linkedThreads and local Git)
// out of this adapter when other methods are added to their RPC groups.
var unaryMethods = map[string]behavior{
	"pullRequests.list":                    pullRequest,
	"pullRequests.listStats":               pullRequest,
	"pullRequests.filterOptions":           pullRequest,
	"pullRequests.routing":                 pullRequest,
	"pullRequests.routingIdentity":         pullRequest,
	"pullRequests.summary":                 pullRequest,
	"pullRequests.stack":                   pullRequest,
	"pullRequests.detail":                  pullRequest,
	"pullRequests.preview":                 pullRequest,
	"pullRequests.checks":                  pullRequest,
	"pullRequests.activity":                pullRequest,
	"pullRequests.reviewGuide":             pullRequest,
	"pullRequests.generateReviewGuide":     pullRequest,
	"pullRequests.threadComments":          pullRequest,
	"pullRequests.diffFileContents":        pullRequest,
	"pullRequests.filesViewed":             pullRequest,
	"pullRequests.changeBreakdown":         pullRequest,
	"pullRequests.setFilesViewed":          pullRequest,
	"pullRequests.runAction":               pullRequest,
	"pullRequests.update":                  pullRequest,
	"pullRequests.comment":                 pullRequest,
	"pullRequests.updateComment":           pullRequest,
	"pullRequests.submitReview":            pullRequest,
	"pullRequests.replyToThread":           pullRequest,
	"pullRequests.setThreadResolution":     pullRequest,
	"pullRequests.setReaction":             pullRequest,
	"pullRequests.reportState":             pullRequest,
	"pullRequests.reviewerCandidates":      pullRequest,
	"pullRequests.requestReviewers":        pullRequest,
	"pullRequests.labelCandidates":         pullRequest,
	"pullRequests.setLabels":               pullRequest,
	"pullRequests.invalidate":              void,
	"issues.list":                          issue,
	"issues.detail":                        issue,
	"issues.comments":                      issue,
	"issues.templates":                     issue,
	"issues.candidates":                    issue,
	"issues.create":                        issue,
	"issues.comment":                       issue,
	"issues.update":                        issue,
	"issues.setState":                      issue,
	"issues.react":                         issue,
	"issueTrackers.list":                   tracker,
	"issueTrackers.connect":                tracker,
	"issueTrackers.bindProject":            tracker,
	"sourceControl.signInStart":            signIn,
	"sourceControl.signInWait":             signIn,
	"sourceControl.signInCancel":           signIn,
	"sourceControl.appAccess":              signedOut,
	"sourceControl.starred":                unstarred,
	"sourceControl.star":                   unstarred,
	"device.testHost":                      device,
	"device.easAccount":                    easAccount,
	"device.simlockIdentity":               simlockIdentity,
	"device.list":                          device,
	"device.configure":                     device,
	"device.open":                          device,
	"device.close":                         device,
	"device.shutdown":                      device,
	"device.detail":                        device,
	"device.action":                        device,
	"workflows.get":                        workflow,
	"workflows.answer":                     workflow,
	"workflows.resume":                     workflow,
	"workflows.cancel":                     workflow,
	"workflows.getDefinition":              definition,
	"workflows.saveDefinition":             definitionChange,
	"workflows.deleteDefinition":           definitionChange,
	"scheduledTasks.upsert":                scheduled,
	"scheduledTasks.setEnabled":            scheduled,
	"scheduledTasks.delete":                scheduled,
	"scheduledTasks.runNow":                scheduled,
	"scheduledTasks.rotateWebhookToken":    scheduled,
	"scheduledTasks.listWebhookDeliveries": scheduled,
	"scheduledTasks.getWebhookDelivery":    scheduled,
	"preview.clearProfile":                 void,
	"preview.reportProfiles":               void,
}

// Unary returns handled=false for methods backed by live services. Successful
// void results are nil, which the RPC host must encode as JSON null.
func Unary(method string, payload map[string]any) (result any, handled bool, err error) {
	kind, ok := unaryMethods[method]
	if !ok {
		return closureUnary(method, payload)
	}
	switch kind {
	case pullRequest:
		return failure("PullRequestOperationError", "Pull request operation unsupported failed: "+pullRequestDetail,
			map[string]any{"operation": "unsupported", "detail": pullRequestDetail})
	case issue:
		return failure("IssueOperationError", "Issue operation unsupported failed: "+issueDetail,
			map[string]any{"operation": "unsupported", "detail": issueDetail})
	case tracker:
		return failure("IssueTrackerConnectionError", "none connection failed: "+trackerDetail,
			map[string]any{"tracker": "none", "reason": "unknown-tracker", "detail": trackerDetail})
	case signIn:
		return failure("SourceControlSignInError", signInDetail,
			map[string]any{"provider": payload["provider"], "host": payload["host"], "reason": "unsupported", "detail": signInDetail})
	case signedOut:
		return map[string]any{"status": "signed-out"}, true, nil
	case unstarred:
		return false, true, nil
	case device:
		if method == "device.list" && payload["inspectOnly"] == true && payload["updateTool"] == nil {
			return deviceState(), true, nil
		}
		return failure("DeviceOperationError", "Device unsupported failed: The device hub could not complete the request.",
			map[string]any{"operation": "unsupported", "reason": "hub_rejected", "cause": deviceDetail})
	case easAccount:
		return failure("DeviceEasAccountError", deviceDetail, map[string]any{"reason": deviceDetail})
	case simlockIdentity:
		return failure("DeviceSimlockIdentityError", deviceDetail, map[string]any{"reason": deviceDetail})
	case workflow:
		return failure("WorkflowRequestError", workflowOff, map[string]any{"message": workflowOff})
	case definition:
		return map[string]any{"directory": "", "single": false, "files": []any{}, "problems": workflowProblems(), "revision": 0, "problem": nil}, true, nil
	case definitionChange:
		return map[string]any{"changed": false, "problems": workflowProblems()}, true, nil
	case scheduled:
		return failure("ScheduledTaskError", scheduledDetail, map[string]any{"message": scheduledDetail})
	default:
		return nil, true, nil
	}
}

func workflowProblems() []any {
	return []any{map[string]any{"message": workflowDetail}}
}

func deviceState() map[string]any {
	return map[string]any{
		"hosts": []any{}, "easHosts": []any{}, "simlockHosts": []any{},
		"hostStatus": "disabled", "hostStatusDetail": deviceDetail,
		"hostStatuses": map[string]any{}, "devices": []any{}, "sessions": []any{},
		"onboardingCompleted": false, "agentAccessEnabled": false,
		"hubBasePath": "/api/devices", "revision": 0,
	}
}

var streamMethods = []string{
	"pullRequests.subscribeRefreshes",
	"pullRequests.subscribeLinkedThreadRefreshes",
	"workflows.subscribe",
	"workflows.counts",
	"scheduledTasks.subscribe",
	"subscribeDeviceState",
}

// Stream returns initial chunks only. For a handled stream without an error,
// the host must keep it open after sending those chunks until cancellation;
// an empty initial slice means never, not an empty chunk or successful Exit.
func Stream(method string, payload map[string]any) (initial []any, handled bool, err error) {
	switch method {
	case "pullRequests.subscribeRefreshes", "pullRequests.subscribeLinkedThreadRefreshes":
		return nil, true, nil
	case "workflows.subscribe":
		return []any{map[string]any{"workflows": []any{}, "runs": []any{}, "questions": []any{}}}, true, nil
	case "workflows.counts":
		return []any{map[string]any{"needsYou": 0, "active": 0, "total": 0}}, true, nil
	case "subscribeDeviceState":
		return []any{deviceState()}, true, nil
	case "scheduledTasks.subscribe":
		_, _, err := failure("ScheduledTaskError", scheduledDetail, map[string]any{"message": scheduledDetail})
		return nil, true, err
	default:
		return closureStream(method, payload)
	}
}

// Methods lists only RPC methods whose current implementation is unavailable.
func Methods() []string {
	methods := make([]string, 0, len(unaryMethods)+len(streamMethods))
	for method := range unaryMethods {
		methods = append(methods, method)
	}
	methods = append(methods, streamMethods...)
	for method := range closureUnaryMethods {
		methods = append(methods, method)
	}
	methods = append(methods, closureStreamMethods...)
	sort.Strings(methods)
	return methods
}
