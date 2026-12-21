package host

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"t3lite.local/server/internal/auth"
)

func TestAuthAccessStreamWrapsInitialAndChangedSnapshots(t *testing.T) {
	service, err := auth.New(auth.Config{BaseDir: t.TempDir(), EnvironmentID: "auth-stream-fixture", BaseURL: "http://127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s := &Server{Auth: service}
	count := 0
	err = s.stream(ctx, "subscribeAuthAccess", Object{}, &auth.Session{}, func(value any) error {
		raw, err := json.Marshal(value)
		if err != nil {
			return err
		}
		var event Object
		if err = json.Unmarshal(raw, &event); err != nil {
			return err
		}
		count++
		if event["version"] != float64(1) || event["type"] != "snapshot" || event["revision"] != float64(count) {
			t.Fatalf("invalid access event envelope: %v", event)
		}
		payload, ok := event["payload"].(map[string]any)
		if !ok {
			t.Fatalf("missing snapshot payload: %v", event)
		}
		links, ok := payload["pairingLinks"].([]any)
		if !ok || len(links) != count-1 {
			t.Fatalf("wrong access snapshot: %v", payload)
		}
		if count == 1 {
			_, err = service.CreatePairing(auth.PairingInput{Label: "fixture", TTL: time.Minute})
			return err
		}
		cancel()
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) || count != 2 {
		t.Fatalf("expected two snapshots then cancellation, count=%d err=%v", count, err)
	}
}
