package queue

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/gofrs/flock"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/nomdex"
)

type State string

const (
	Waiting State = "waiting"
	Running State = "running"
	Failed  State = "failed"
	Held    State = "paused"
)

var (
	ErrQueued  = errors.New("already in the queue")
	ErrMissing = errors.New("not in the queue")
	ErrRunning = errors.New("downloading right now, pause it first")
)

// File is an unfinished download that belongs to an item
type File struct {
	Label   string `json:"label"`
	Path    string `json:"path"`
	Quality string `json:"quality,omitempty"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Size    int64  `json:"size,omitempty"`
}

type Item struct {
	ID    int         `json:"id"`
	Kind  nomdex.Kind `json:"kind"`
	Media string      `json:"media"`
	// Older queues only have this one
	TMDB     int    `json:"tmdb,omitempty"`
	Title    string `json:"title"`
	Seasons  string `json:"seasons,omitempty"`
	Episodes string `json:"episodes,omitempty"`
	Quality  string `json:"quality,omitempty"`
	Profile  string `json:"profile,omitempty"`
	// Settings only for this one
	Settings map[string]string `json:"settings,omitempty"`
	Priority *int              `json:"priority,omitempty"`
	State    State             `json:"state"`
	Paused   bool              `json:"paused,omitempty"`
	// The next resumed hook has already run
	Quiet   bool      `json:"quiet,omitempty"`
	Tries   int       `json:"tries,omitempty"`
	RetryAt time.Time `json:"retry_at,omitzero"`
	Error   string    `json:"error,omitempty"`
	// Qualities there were when the one asked for was missing
	Available []string  `json:"available,omitzero"`
	Files     []File    `json:"files,omitempty"`
	Added     time.Time `json:"added"`
}

func (i Item) same(o Item) bool {
	return i.Kind == o.Kind && i.Media == o.Media && i.Seasons == o.Seasons && i.Episodes == o.Episodes && i.Profile == o.Profile
}

// Hook gives the details for when this was added
func (i Item) Hook(m nomdex.Media) hook.Details {
	d := hook.For(m)
	d.Event, d.Season, d.Episode, d.Quality = "added", i.Seasons, i.Episodes, i.Quality
	return d
}

// Time between automatic retries
var backoff = []time.Duration{5 * time.Minute, 30 * time.Minute, 3 * time.Hour, 24 * time.Hour}

// LastTry is true if a failure now means giving up
func (i Item) LastTry() bool { return i.Tries >= len(backoff) }

type Queue struct{ dir string }

func Open() (Queue, error) {
	d, err := config.StateDir()
	return Queue{d}, err
}

type file struct {
	Next   int    `json:"next"`
	Paused bool   `json:"paused,omitempty"`
	Items  []Item `json:"items"`
}

func (q Queue) read() (file, error) {
	f := file{Next: 1}
	b, err := os.ReadFile(filepath.Join(q.dir, "queue.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, err
	}
	if err := json.Unmarshal(b, &f); err != nil {
		return f, fmt.Errorf("queue file is damaged: %w", err)
	}
	for i, it := range f.Items {
		if it.Media == "" {
			f.Items[i].Media = nomdex.Ask(it.Kind, strconv.Itoa(it.TMDB))
		}
	}
	return f, nil
}

func (q Queue) edit(fn func(*file) error) error {
	l := flock.New(filepath.Join(q.dir, "queue.lock"))
	if err := l.Lock(); err != nil {
		return err
	}
	defer l.Unlock()
	f, err := q.read()
	if err != nil {
		return err
	}
	if err := fn(&f); err != nil {
		return err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp := filepath.Join(q.dir, "queue.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(q.dir, "queue.json"))
}

func (f *file) find(id int) (int, error) {
	for i, it := range f.Items {
		if it.ID == id {
			return i, nil
		}
	}
	return 0, fmt.Errorf("%s: %w", strconv.Itoa(id), ErrMissing)
}

func (q Queue) Items() ([]Item, error) {
	f, err := q.read()
	return f.Items, err
}

func (q Queue) Add(it Item) (Item, error) {
	err := q.edit(func(f *file) error {
		for _, o := range f.Items {
			if o.same(it) {
				it = o
				return ErrQueued
			}
		}
		it.ID, it.State, it.Added = f.Next, Waiting, time.Now()
		f.Next++
		f.Items = append(f.Items, it)
		return nil
	})
	return it, err
}

func (q Queue) Remove(id int) error {
	return q.edit(func(f *file) error {
		i, err := f.find(id)
		if err != nil {
			return err
		}
		if f.Items[i].State == Running && !f.Items[i].Paused && !f.Paused {
			return ErrRunning
		}
		f.Items = append(f.Items[:i], f.Items[i+1:]...)
		return nil
	})
}

func (q Queue) Retry(id int) error {
	return q.edit(func(f *file) error {
		i, err := f.find(id)
		if err != nil {
			return err
		}
		if f.Items[i].Paused {
			return ErrPaused
		}
		if it := &f.Items[i]; it.State != Running {
			it.State, it.Tries, it.RetryAt, it.Error, it.Available = Waiting, 0, time.Time{}, "", nil
		}
		return nil
	})
}

// Held by the only worker allowed to run
type Worker struct {
	q Queue
	l *flock.Flock
}

func (q Queue) Work() (w Worker, ok bool, err error) {
	l := flock.New(filepath.Join(q.dir, "worker.lock"))
	if ok, err = l.TryLock(); !ok || err != nil {
		return w, false, err
	}
	// Reset items from a crashed worker
	err = q.edit(func(f *file) error {
		for i := range f.Items {
			if f.Items[i].State == Running {
				f.Items[i].State = Waiting
			}
		}
		return nil
	})
	if err != nil {
		l.Unlock()
		return w, false, err
	}
	return Worker{q, l}, true, nil
}

func (w Worker) Close() { w.l.Unlock() }

func (w Worker) Next(now time.Time) (it Item, ok bool, err error) {
	err = w.q.edit(func(f *file) error {
		if f.Paused {
			return nil
		}
		// Skip shows already downloading
		busy := map[string]bool{}
		for _, x := range f.Items {
			if x.State == Running {
				busy[x.Media] = true
			}
		}
		for i, x := range f.Items {
			if x.State == Waiting && !x.Paused && !x.RetryAt.After(now) && !busy[x.Media] {
				f.Items[i].State = Running
				it, ok = f.Items[i], true
				f.Items[i].Quiet = false
				return nil
			}
		}
		return nil
	})
	return it, ok, err
}

// Finish removes an item that worked and keeps one that failed with the reason, final skips the retries
func (w Worker) Finish(id int, now time.Time, cause error, final bool, available []string) error {
	return w.q.edit(func(f *file) error {
		i, err := f.find(id)
		if err != nil {
			return err
		}
		if cause == nil {
			f.Items = append(f.Items[:i], f.Items[i+1:]...)
			return nil
		}
		it := &f.Items[i]
		it.Error, it.Available = cause.Error(), available
		if !final && it.Tries < len(backoff) {
			it.State, it.RetryAt = Waiting, now.Add(backoff[it.Tries])
		} else {
			it.State, it.RetryAt = Failed, time.Time{}
		}
		it.Tries++
		return nil
	})
}

// Try again at a set time without counting a try
func (w Worker) Later(id int, at time.Time, why error) error {
	return w.q.edit(func(f *file) error {
		i, err := f.find(id)
		if err == nil {
			f.Items[i].State, f.Items[i].RetryAt, f.Items[i].Error, f.Items[i].Available = Waiting, at, why.Error(), nil
		}
		return err
	})
}

// Keep remembers an unfinished file, so it can be found while it isn't downloading
func (w Worker) Keep(id int, x File) error {
	return w.q.edit(func(f *file) error {
		i, err := f.find(id)
		if err == nil {
			it := &f.Items[i]
			it.Files = append(slices.DeleteFunc(it.Files, func(o File) bool { return o.Label == x.Label }), x)
		}
		return err
	})
}

// Forget a file that isn't unfinished any more
func (w Worker) Forget(id int, label string) error {
	return w.q.edit(func(f *file) error {
		i, err := f.find(id)
		if err == nil {
			f.Items[i].Files = slices.DeleteFunc(f.Items[i].Files, func(o File) bool { return o.Label == label })
		}
		return err
	})
}

// Return an unfinished item without counting a try
func (w Worker) PutBack(id int) error {
	return w.q.edit(func(f *file) error {
		i, err := f.find(id)
		if err == nil {
			f.Items[i].State = Waiting
		}
		return err
	})
}
