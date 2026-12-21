package system

import "t3lite.local/server/internal/requests"

// SetRequestAnswers installs the host-owned answer boundary. The host owns its Close lifecycle.
func (s *Service) SetRequestAnswers(service *requests.Service) {
	s.mu.Lock()
	s.requestAnswers = service
	s.mu.Unlock()
}
func (s *Service) RequestAnswers() *requests.Service {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.requestAnswers
}
