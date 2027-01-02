package worker

import (
	"errors"
	"slices"
	"time"

	"github.com/caelen-cater/iris/internal/download"
	"github.com/caelen-cater/iris/internal/queue"
)

// How long to wait for a download to stop
var patience = 30 * time.Second

// Cancel stops an item, deletes what it left unfinished and takes it out of the queue
func Cancel(q queue.Queue, id int) error {
	// A paused one won't start again while this waits
	if _, _, err := q.Pause(id); err != nil && !errors.Is(err, queue.ErrFailed) {
		return err
	}
	var items []queue.Item
	var it queue.Item
	for start := time.Now(); ; time.Sleep(100 * time.Millisecond) {
		var err error
		if items, err = q.Items(); err != nil {
			return err
		}
		i := slices.IndexFunc(items, func(x queue.Item) bool { return x.ID == id })
		if i < 0 {
			return errors.New("it finished before it could be cancelled")
		}
		it = items[i]
		if it.State != queue.Running {
			break
		}
		// Give a worker that only just started time to say so
		if _, up := Current(); !up && time.Since(start) > time.Second {
			break
		}
		if time.Since(start) > patience {
			return errors.New("it's still stopping, so it's only paused for now")
		}
	}
	for _, f := range it.Files {
		// Another item can be downloading the same file
		shared := slices.ContainsFunc(items, func(x queue.Item) bool {
			return x.ID != id && slices.ContainsFunc(x.Files, func(o queue.File) bool { return o.Path == f.Path })
		})
		if shared {
			continue
		}
		if err := download.Delete(f.Path); err != nil {
			return err
		}
	}
	return q.Remove(id)
}
