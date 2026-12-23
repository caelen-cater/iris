package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

// Hooks can print warnings at the same time as a command
type shared struct {
	mu sync.Mutex
	io.Writer
}

func (s *shared) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Writer.Write(b)
}

func (a *app) warn(to io.Writer) func(string) {
	return func(s string) {
		if a.json {
			json.NewEncoder(to).Encode(map[string]string{"event": "warning", "reason": s})
			return
		}
		fmt.Fprintln(to, "warning:", s)
	}
}
