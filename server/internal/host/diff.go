package host

import "context"

func (s *Server) threadDiff(context.Context, Object, bool) (any, error) {
	return nil, errGitDisabled
}
