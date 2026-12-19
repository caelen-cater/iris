package job

import (
	"context"
	"sync"
)

// Limit downloads running at once, priority episodes hold back the rest
type Slots struct {
	N     int
	mu    sync.Mutex
	c     *sync.Cond
	used  int
	first int
}

func NewSlots(n int) *Slots {
	s := &Slots{N: max(n, 1)}
	s.c = sync.NewCond(&s.mu)
	return s
}

func (s *Slots) take(ctx context.Context, first bool) error {
	stop := context.AfterFunc(ctx, func() {
		s.mu.Lock()
		s.c.Broadcast()
		s.mu.Unlock()
	})
	defer stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	for ctx.Err() == nil && (s.used >= s.N || (!first && s.first > 0)) {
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

// Hold back other downloads while priority episodes run
func (s *Slots) hold(by int) {
	s.mu.Lock()
	s.first += by
	s.c.Broadcast()
	s.mu.Unlock()
}
