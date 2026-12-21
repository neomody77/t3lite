package system

import (
	"context"
	"reflect"
	"time"
)

func (s *Service) publishCleanup(report Object) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.report = copyObject(report)
	for c := range s.reportChanges {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}
func (s *Service) subscribeCleanup(ctx context.Context) <-chan Object {
	out := make(chan Object, 1)
	change := make(chan struct{}, 1)
	s.mu.Lock()
	s.reportChanges[change] = struct{}{}
	out <- copyObject(s.report)
	s.mu.Unlock()
	go func() {
		defer close(out)
		defer func() { s.mu.Lock(); delete(s.reportChanges, change); s.mu.Unlock() }()
		for {
			select {
			case <-ctx.Done():
				return
			case <-change:
				s.mu.Lock()
				value := copyObject(s.report)
				s.mu.Unlock()
				select {
				case out <- value:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out
}
func (s *Service) subscribeDatabase(ctx context.Context) (<-chan Object, error) {
	value, e := s.databaseStorage(ctx)
	if e != nil {
		return nil, e
	}
	out := make(chan Object, 1)
	out <- obj(value)
	go func() {
		defer close(out)
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				next, e := s.databaseStorage(ctx)
				if e != nil {
					continue
				}
				if reflect.DeepEqual(next, value) {
					continue
				}
				value = next
				select {
				case out <- obj(next):
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}
