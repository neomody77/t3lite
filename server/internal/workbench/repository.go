package workbench

import (
	"context"
	"net/http"
	"t3lite.local/server/internal/workspace"
)

// HTTPClient remains in Config for source compatibility; lookup is disabled.
type HTTPClient interface {
	Do(*http.Request) (*http.Response, error)
}

func (s *Service) lookupRepository(_ context.Context, input Object) (Object, error) {
	provider := text(input["provider"])
	switch provider {
	case "github", "gitlab", "forgejo", "bitbucket", "azure-devops", "unknown":
	default:
		provider = "unknown"
	}
	return nil, typed("SourceControlRepositoryError", Object{"provider": provider, "operation": "lookupRepository", "detail": workspace.GitDisabledMessage}, nil)
}
