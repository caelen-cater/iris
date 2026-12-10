package job

import (
	"context"
	"sync"
)

// Limit downloads running at once
type Slots struct {
	N    int
	mu   sync.Mutex
	c    *sync.Cond
	used int
}

func NewSlots(n int) *Slots {
	s := &Slots{N: max(n, 1)}
	s.c = sync.NewCond(&s.mu)
	return s
}

func (s *Slots) take(ctx context.Context) error {
	stop := context.AfterFunc(ctx, func() {
		s.mu.Lock()
		s.c.Broadcast()
		s.mu.Unlock()
	})
	defer stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	for ctx.Err() == nil && s.used >= s.N {
		s.c.Wait()
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.used++
	return nil
}

func (s *Slots) give() {
	s.mu.Lock()
	s.used--
	s.c.Broadcast()
	s.mu.Unlock()
}
