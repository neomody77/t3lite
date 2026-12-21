package host

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestHostCapabilityContracts(t *testing.T) {
	s, ctx := archiveFixture(t)
	caps := s.Descriptor()["capabilities"].(Object)
	// Peer management alone does not provide cross-environment agent execution.
	// Cleanup only covers private scratch files, not the host's storage settings.
	for _, key := range []string{"peerLinks", "storageCleanup", "storageCleanupRun"} {
		if caps[key] == true {
			t.Errorf("incomplete capability advertised: %s", key)
		}
	}

	t.Run("threadStop", func(t *testing.T) {
		if caps["threadStop"] != true {
			t.Fatal("clients cannot stop a thread without an active run")
		}
		if _, err := s.Engine.MutateProject(ctx, Object{"type": "project.create", "commandId": "project", "projectId": "project", "workspaceRoot": s.Config.Cwd, "title": "project"}); err != nil {
			t.Fatal(err)
		}
		const rpc = "orchestration.dispatchCommand"
		created, err := s.unary(ctx, rpc, Object{"type": "thread.create", "commandId": "create", "threadId": "idle", "projectId": "project", "title": "idle", "modelSelection": Object{"instanceId": "fixture", "model": "offline"}})
		if err != nil {
			t.Fatal(err)
		}
		ack, err := s.unary(ctx, rpc, Object{"type": "thread.stop", "commandId": "stop", "threadId": "idle"})
		if err != nil {
			t.Fatal(err)
		}
		if seq, ok := ack.(Object)["sequence"].(int64); !ok || seq <= 0 || seq != created.(Object)["sequence"] {
			t.Fatalf("idle stop must acknowledge the current sequence: create=%v stop=%v", created, ack)
		}
	})

	t.Run("databaseStorage", func(t *testing.T) {
		if caps["databaseStorage"] != true {
			t.Fatal("database status stream is undiscoverable")
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		done := errors.New("received database status")
		err := s.stream(ctx, "server.getDatabaseStorage", Object{}, nil, func(value any) error {
			status := value.(Object)
			if status["databaseBytes"].(int64) <= 0 || status["reclaimableBytes"].(int64) < 0 || status["compactCommand"].(string) == "" || status["canReclaim"] != false {
				t.Fatalf("invalid database status: %v", status)
			}
			return done
		})
		if err != done {
			t.Fatalf("database status stream: %v", err)
		}
	})
}

func TestCrossThreadCommandScopes(t *testing.T) {
	const method = "orchestration.dispatchCommand"
	s := &Server{Config: Config{RPCScopes: map[string]string{method: "orchestration:operate"}}}
	for _, kind := range []string{"thread.fork", "thread.merge_back"} {
		scopes := s.requiredScopes(method, Object{"type": kind})
		if len(scopes) != 2 || scopes[0] != "orchestration:operate" || scopes[1] != "orchestration:read" {
			t.Fatalf("%s: %v", kind, scopes)
		}
	}
}

func TestRetainedProjectAndThreadCapabilities(t *testing.T) {
	s := &Server{}
	caps := s.Descriptor()["capabilities"].(Object)
	for _, key := range []string{"projectOrganization", "threadAutoSettleOptOut", "threadSettlement", "threadForceStop", "commandOutputStreaming", "freshContext", "sideChats"} {
		if caps[key] != true {
			t.Errorf("clients cannot discover %s", key)
		}
	}
}
