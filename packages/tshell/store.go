package tshell

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

type SecretStore struct {
	mu   sync.Mutex
	path string
	data map[string]string
}

func OpenSecretStore(storePath string) (*SecretStore, error) {
	dir := filepath.Dir(storePath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, fmt.Errorf("chmod data directory: %w", err)
	}
	data := make(map[string]string)
	raw, err := os.ReadFile(storePath)
	if err == nil {
		if len(strings.TrimSpace(string(raw))) > 0 {
			if err := json.Unmarshal(raw, &data); err != nil {
				return nil, fmt.Errorf("parse secret store: %w", err)
			}
		}
		_ = os.Chmod(storePath, 0o600)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("read secret store: %w", err)
	}
	return &SecretStore{path: storePath, data: data}, nil
}

func OpenAppSecretStore(dataDir, appID, legacyPath string) (*SecretStore, error) {
	targetPath := filepath.Join(dataDir, "apps", appID, "secrets.json")
	if _, err := os.Stat(targetPath); errors.Is(err, os.ErrNotExist) && strings.TrimSpace(legacyPath) != "" {
		if raw, readErr := os.ReadFile(legacyPath); readErr == nil && len(strings.TrimSpace(string(raw))) > 0 {
			var legacy map[string]string
			if json.Unmarshal(raw, &legacy) == nil {
				encoded, marshalErr := json.Marshal(legacy)
				if marshalErr == nil {
					if err := writeFileAtomic(targetPath, encoded, ".secrets-migrate-*.tmp"); err != nil {
						return nil, fmt.Errorf("migrate legacy secret store: %w", err)
					}
				}
			}
		}
	}
	return OpenSecretStore(targetPath)
}

func (s *SecretStore) Path() string {
	return s.path
}

func (s *SecretStore) Get(key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.data[key]
	return v, ok
}

func (s *SecretStore) Set(key, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = value
	return s.persistLocked()
}

func (s *SecretStore) Delete(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.data[key]; !ok {
		return nil
	}
	delete(s.data, key)
	return s.persistLocked()
}

func (s *SecretStore) persistLocked() error {
	encoded, err := json.Marshal(s.data)
	if err != nil {
		return err
	}
	return writeFileAtomic(s.path, encoded, ".secrets-*.tmp")
}

func writeFileAtomic(targetPath string, content []byte, tempPattern string) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, tempPattern)
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
