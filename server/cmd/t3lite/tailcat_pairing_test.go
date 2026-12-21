package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"t3lite.local/server/internal/auth"
	"t3lite.local/server/internal/tailcat"
)

type fakePairingService struct {
	created []auth.PairingInput
	revoked string
}

func (s *fakePairingService) CreatePairing(input auth.PairingInput) (*auth.PairingCredential, error) {
	s.created = append(s.created, input)
	return &auth.PairingCredential{ID: "fixture-id", Credential: "fixture-code"}, nil
}

func (s *fakePairingService) RevokePairing(id string) (bool, error) {
	s.revoked = id
	return true, nil
}

func TestTailcatPairingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "link")
	service := &fakePairingService{}
	input := auth.PairingInput{Label: "fixture", TTL: 3 * time.Minute}
	write := func(env string) error {
		return writeTailcatPairing(path, service, input, env, func(id, code string) (string, error) {
			return tailcat.BuildPairingLink("tcFixture+/=", 4545, id, code)
		})
	}
	if err := write("fake-env"); err != nil {
		t.Fatal(err)
	}
	if err := write("another-env"); err == nil || len(service.created) != 1 || service.revoked != "" {
		t.Fatal("existing output must prevent another grant")
	}
	if got := service.created[0]; got.Label != input.Label || got.TTL != input.TTL || got.Scopes != nil || got.Access != "" {
		t.Fatal("unexpected pairing options")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("expected owner-only output")
	}
	data, err := os.ReadFile(path)
	want, _ := tailcat.BuildPairingLink("tcFixture+/=", 4545, "fake-env", "fixture-code")
	if err != nil || string(data) != want+"\n" {
		t.Fatal("expected exactly the original mobile link")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := write(""); err == nil || strings.Contains(err.Error(), "fixture-code") || strings.Contains(err.Error(), "tcFixture") || service.revoked != "fixture-id" {
		t.Fatal("link failure must revoke the pairing and redact errors")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("failed output left behind")
	}
}
