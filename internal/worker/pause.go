package worker

import (
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/queue"
)

// Pause holds or resumes an item and runs the hooks for it
func Pause(q queue.Queue, hooks *hook.Runner, id int, on bool) (it queue.Item, changed bool, err error) {
	// Read this first, a paused download soon leaves the list
	s, up := Current()
	do, event := q.Resume, "resumed"
	if on {
		do, event = q.Pause, "paused"
	}
	if it, changed, err = do(id); err != nil || !changed {
		return it, false, err
	}
	d := it.Hook(nomdex.Media{Kind: it.Kind, ID: it.Media, TMDB: it.TMDB, Title: it.Title}.Split())
	d.Event = event
	// Add the file if it's only downloading one
	var mine []Active
	for _, a := range s.Active {
		if up && a.Item == id && a.File != "" {
			mine = append(mine, a)
		}
	}
	if len(mine) == 1 {
		d.File, d.Quality, d.Size = mine[0].File, mine[0].Quality, max(mine[0].Total, 0)
	}
	hooks.Fire(d)
	return it, true, nil
}

// PauseAll holds or resumes the whole queue, its hooks get no title
func PauseAll(q queue.Queue, hooks *hook.Runner, on bool) (changed bool, err error) {
	do, event := q.ResumeAll, "resumed"
	if on {
		do, event = q.PauseAll, "paused"
	}
	if changed, err = do(); changed && err == nil {
		hooks.Fire(hook.Details{Event: event})
	}
	return changed, err
}
