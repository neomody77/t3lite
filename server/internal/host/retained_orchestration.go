package host

import (
	"context"

	"t3lite.local/server/internal/orchestration"
)

func (s *Server) retainedUnary(ctx context.Context, method string, p Object) (any, bool, error) {
	switch method {
	case "orchestration.forceStopThread":
		value, err := s.Engine.ForceStopThread(ctx, p)
		return value, true, err
	case "orchestration.getThreadLinkMetadata":
		ids := make([]string, 0, len(orchestration.Arr(p["threadIds"])))
		for _, value := range orchestration.Arr(p["threadIds"]) {
			ids = append(ids, orchestration.Text(value))
		}
		value, err := s.Engine.ThreadLinkMetadata(ctx, ids)
		return value, true, err
	case "orchestration.getNativeChildWork":
		value, err := s.Engine.NativeChildWork(ctx, orchestration.Text(p["threadId"]))
		return value, true, err
	}
	return nil, false, nil
}
func (s *Server) retainedStream(ctx context.Context, method string, p Object, send func(any) error) (bool, error) {
	switch method {
	case "orchestration.subscribeCommandOutput":
		return true, s.Engine.StreamCommandOutput(ctx, orchestration.Text(p["threadId"]), orchestration.Text(p["itemId"]), send)
	case "orchestration.subscribePromptSuggestion":
		return true, s.Engine.StreamPromptSuggestion(ctx, orchestration.Text(p["threadId"]), send)
	}
	return false, nil
}
