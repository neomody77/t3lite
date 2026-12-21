package host

import (
	"context"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/requests"
)

func (s *Server) answerUnary(ctx context.Context, method string, p Object) (any, bool, error) {
	tag := ""
	switch method {
	case "secrets.answerRequest":
		tag = "SecretRequestError"
	case "agentFeedback.answerRequest":
		tag = "AgentFeedbackRequestError"
	default:
		return nil, false, nil
	}
	// This helper also protects direct host callers that bypass the socket's payload/scope middleware.
	normalized, e := requests.Decode(method, p)
	if e != nil {
		return nil, true, e
	}
	scopes := []string{"orchestration:operate"}
	if method == "secrets.answerRequest" && normalized["answer"].(map[string]any)["type"] == "reference" {
		scopes = append(scopes, "providers:manage")
	}
	session := auth.CurrentSession(ctx)
	if s.Auth != nil {
		e = s.Auth.CheckSession(session, scopes...)
	} else {
		e = auth.RequireScopes(session, scopes...)
	}
	if e != nil {
		return nil, true, e
	}
	var service *requests.Service
	if s.System != nil {
		service = s.System.RequestAnswers()
	}
	if service == nil {
		return nil, true, &requests.Error{Tag: tag, Reason: "not_found"}
	}
	return service.Dispatch(ctx, method, normalized)
}
