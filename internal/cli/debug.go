package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"
)

func (a *app) debugTo(w io.Writer) func(string) {
	var mu sync.Mutex
	return func(s string) {
		mu.Lock()
		defer mu.Unlock()
		if a.json {
			json.NewEncoder(w).Encode(map[string]string{"event": "debug", "detail": s})
			return
		}
		fmt.Fprintln(w, "debug:", s)
	}
}
