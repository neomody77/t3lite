package host

import (
	"context"
	"errors"

	"t3lite.local/server/internal/orchestration"
)

func (s *Server) notifyPeer(ctx context.Context, threadID string, notice Object) error {
	id := orchestration.Text(notice["messageId"])
	requestID := orchestration.Text(notice["requestId"])
	text := orchestration.Text(notice["text"])
	if id == "" || requestID == "" || text == "" {
		return errors.New("link notice is missing its stable identity or text")
	}
	cmd := Object{"type": "message.dispatch", "commandId": "peer-notice:" + requestID, "threadId": threadID, "messageId": id, "text": text, "attachments": []any{}, "createdBy": "agent", "creationSource": "server", "dispatchMode": Object{"type": "queue_after_active"}}
	if notification, ok := notice["notification"]; ok {
		cmd["notification"] = notification
	}
	_, err := s.Engine.Dispatch(ctx, cmd)
	return err
}
