package system

import (
	"context"
	"testing"
)

func TestSourceControlDiscoveryDoesNotExecuteTools(t *testing.T) {
	s := &Service{config: Config{Command: func(context.Context, string, ...string) ([]byte, error) {
		t.Fatal("disabled source control discovery executed a command")
		return nil, nil
	}}}
	result := s.discoverSourceControl(context.Background())
	for _, key := range []string{"versionControlSystems", "sourceControlProviders"} {
		entries, ok := result[key].([]Object)
		if !ok || len(entries) != 0 {
			t.Fatalf("disabled discovery advertised %s: %v", key, result[key])
		}
	}
}
