package worker

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/job"
	"github.com/caelen-cater/iris/internal/queue"
	"github.com/caelen-cater/iris/internal/throttle"
)

var ErrBusy = errors.New("another worker is already running")

type Active struct {
	Item    int        `json:"item"`
	Label   string     `json:"label"`
	Quality string     `json:"quality,omitempty"`
	Note    string     `json:"note,omitempty"`
	Info    string     `json:"info,omitempty"`
	File    string     `json:"file,omitempty"`
	From    string     `json:"from,omitempty"`
	To      string     `json:"to,omitempty"`
	Mirror  string     `json:"mirror,omitempty"`
	Status  job.Status `json:"status"`
	Done    int64      `json:"done"`
	Total   int64      `json:"total"`
}

type State struct {
	Active  []Active  `json:"active"`
	Problem string    `json:"problem,omitempty"`
	Warning string    `json:"warning,omitempty"`
	At      time.Time `json:"at"`
}

func statePath() (string, error) {
	d, err := config.StateDir()
	return filepath.Join(d, "progress.json"), err
}

// Stale state means no worker is running
func Current() (State, bool) {
	var s State
	path, err := statePath()
	if err != nil {
		return s, false
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &s) != nil {
		return s, false
	}
	return s, time.Since(s.At) < 10*time.Second
}

type board struct {
	mu    sync.Mutex
	s     State
	last  time.Time
	hooks *hook.Runner
}

func (b *board) event(item int, e job.Event) {
	b.mu.Lock()
	defer b.mu.Unlock()
	a := Active{Item: item, Label: e.Label, Quality: e.Quality, Note: e.Note, File: e.File, From: e.From, To: e.To, Mirror: e.Mirror, Status: e.Status, Done: e.Done, Total: e.Total}
	i := slices.IndexFunc(b.s.Active, func(x Active) bool { return x.Item == item && x.Label == e.Label })
	if i >= 0 {
		a.Info = b.s.Active[i].Info
	}
	// Show notes next to the progress instead of replacing it
	if e.Status == job.Noted {
		if i < 0 {
			a.Status, a.Note = job.Starting, ""
		} else {
			a = b.s.Active[i]
		}
		if a.Info != "" && !strings.Contains(a.Info, e.Note) {
			a.Info += ", " + e.Note
		} else if a.Info == "" {
			a.Info = e.Note
		}
	}
	switch {
	case e.Status.Over() && i >= 0:
		b.s.Active = slices.Delete(b.s.Active, i, i+1)
	case e.Status.Over():
	case i >= 0:
		b.s.Active[i] = a
	default:
		b.s.Active = append(b.s.Active, a)
	}
	if time.Since(b.last) > 400*time.Millisecond {
		b.write()
	}
}

func (b *board) drop(item int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.s.Active = slices.DeleteFunc(b.s.Active, func(a Active) bool { return a.Item == item })
}

func (b *board) problem(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.s.Problem = ""
	if err != nil {
		b.s.Problem = err.Error()
	}
	b.write()
}

func (b *board) write() {
	path, err := statePath()
	if err != nil {
		return
	}
	b.last = time.Now()
	b.s.At = b.last
	b.s.Warning = b.hooks.Warning()
	x, _ := json.Marshal(b.s)
	if os.WriteFile(path+".tmp", x, 0o600) == nil {
		os.Rename(path+".tmp", path)
	}
}

type Worker struct {
	Queue queue.Queue
	// Build a runner per item so config changes apply
	Runner   func(on func(job.Event)) (*job.Runner, error)
	Parallel int
	Poll     time.Duration
	On       func(job.Event)
	Hooks    *hook.Runner
}

func New(q queue.Queue, parallel int) Worker {
	return Worker{Queue: q, Parallel: parallel, Poll: 2 * time.Second, Runner: func(on func(job.Event)) (*job.Runner, error) {
		c, err := config.Load()
		if err != nil {
			return nil, err
		}
		return job.New(c, on)
	}}
}

// Process the queue, drain stops once nothing is ready
func (w Worker) Run(ctx context.Context, drain bool) (failed int, err error) {
	h, ok, err := w.Queue.Work()
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, ErrBusy
	}
	defer h.Close()
	defer func() {
		if p, err := statePath(); err == nil {
			os.Remove(p)
		}
	}()

	slots := job.NewSlots(w.Parallel)
	b := &board{hooks: w.Hooks}
	var onMu sync.Mutex
	type result struct {
		id  int
		err error
	}
	done := make(chan result)
	running := map[int]context.CancelCauseFunc{}
	for {
		var problem error
		// Apply a changed speed limit to downloads already running
		if c, err := config.Load(); err == nil {
			throttle.Shared.Set(c.SpeedLimit, c.SpeedHours)
		}
		if ids, err := h.Stopped(slices.Collect(maps.Keys(running))); err == nil {
			for _, id := range ids {
				running[id](job.ErrPaused)
			}
		}
		for len(running) < slots.N && ctx.Err() == nil {
			id, files := new(int), map[string]queue.File{}
			r, err := w.Runner(func(e job.Event) {
				b.event(*id, e)
				remember(h, *id, files, e)
				if w.On != nil {
					onMu.Lock()
					defer onMu.Unlock()
					w.On(e)
				}
			})
			if err != nil {
				problem = err
				break
			}
			it, ok, err := h.Next(time.Now())
			if err != nil {
				problem = err
				break
			}
			if !ok {
				break
			}
			*id, r.Slots, r.Hooks, r.Retries, r.Quiet = it.ID, slots, w.Hooks, !it.LastTry(), it.Quiet
			for _, f := range it.Files {
				files[f.Label] = f
			}
			ctx, stop := context.WithCancelCause(ctx)
			running[it.ID] = stop
			go func() { done <- result{it.ID, w.do(ctx, h, r, it)} }()
		}
		if len(running) == 0 && (drain || ctx.Err() != nil) {
			return failed, problem
		}
		b.problem(problem)

		// Wait for running downloads to stop
		stopped := ctx.Done()
		if ctx.Err() != nil {
			stopped = nil
		}
		select {
		case <-stopped:
		case d := <-done:
			running[d.id](nil)
			delete(running, d.id)
			b.drop(d.id)
			if d.err != nil {
				failed++
			}
			if len(running) == 0 && ctx.Err() == nil && w.empty() {
				w.Hooks.Fire(hook.Details{Event: "queue-finished"})
			}
		case <-time.After(w.Poll):
		}
	}
}

// Write down which files are unfinished whenever that changes
func remember(h queue.Worker, id int, files map[string]queue.File, e job.Event) {
	old, had := files[e.Label]
	switch e.Status {
	case job.Fetching:
		f := queue.File{Label: e.Label, Path: e.File, Quality: e.Quality, From: e.From, To: e.To, Size: max(e.Total, 0)}
		if f != old && h.Keep(id, f) == nil {
			files[e.Label] = f
		}
	case job.Uploading, job.Saved, job.Skipped:
		if had && h.Forget(id, e.Label) == nil {
			delete(files, e.Label)
		}
	}
}

// Failed items stay listed but nothing will happen to them
func (w Worker) empty() bool {
	items, err := w.Queue.Items()
	return err == nil && !slices.ContainsFunc(items, func(it queue.Item) bool { return it.State != queue.Failed })
}

func (w Worker) do(ctx context.Context, h queue.Worker, r *job.Runner, it queue.Item) error {
	err := r.Run(ctx, job.Request{
		Kind: it.Kind, ID: it.Media, Seasons: it.Seasons, Episodes: it.Episodes,
		Quality: it.Quality, Profile: it.Profile, Settings: it.Settings, Priority: it.Priority, Title: it.Title,
	})
	if err != nil && ctx.Err() != nil {
		back := h.PutBack(it.ID)
		if errors.Is(back, queue.ErrMissing) {
			back = nil // Removed while it was stopping
		}
		if context.Cause(ctx) == job.ErrPaused {
			return back
		}
		return errors.Join(ctx.Err(), back)
	}
	if job.OnlyOpen(err) {
		return errors.Join(err, h.Later(it.ID, time.Now().Add(5*time.Minute), err))
	}
	return errors.Join(err, h.Finish(it.ID, time.Now(), err, job.Final(err), job.Available(err)))
}
