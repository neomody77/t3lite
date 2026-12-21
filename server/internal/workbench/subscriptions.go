package workbench

import (
	"context"
	"t3lite.local/server/internal/workspace"
)

func (s *Service) subscribeVCS(ctx context.Context, method string, p Object, _ func(any) error) error {
	if ctx.Err() != nil {
		return nil
	}
	// The old success schemas have no disabled state. isRepo:false would falsely
	// describe existing repositories, so use their declared GitManagerError.
	return typed("GitManagerError", Object{"operation": method, "cwd": text(p["cwd"]), "detail": workspace.GitDisabledMessage}, nil)
}

func (s *Service) subscribeSetup(ctx context.Context, _ string, emit func(any) error) error {
	if ctx.Err() != nil {
		return nil
	}
	// Null means there is no app-owned setup. No producer, timer or observer runs.
	if err := emit(nil); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
	case <-s.done:
	}
	return nil
}
