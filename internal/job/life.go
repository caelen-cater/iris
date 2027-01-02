package job

import (
	"errors"
	"os"
	"strconv"
	"time"

	"github.com/caelen-cater/iris/internal/download"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/library"
	"github.com/caelen-cater/iris/internal/nomdex"
)

// Follow one download and run hooks as it changes
type life struct {
	hooks   *hook.Runner
	d       hook.Details
	runtime time.Duration
	// Hold back the failed hook if there will be another try
	retries bool
	quiet   bool

	started, paused, ready, whole bool
	// Where the speed is measured from
	from   int64
	since  time.Time
	looked time.Time
}

func (r *Runner) follow(m nomdex.Media, ep *nomdex.Episode) *life {
	l := &life{hooks: r.Hooks, d: hook.For(m), retries: r.Retries, quiet: r.Quiet}
	if ep != nil {
		l.d.Season, l.d.Episode = strconv.Itoa(ep.Season), strconv.Itoa(ep.Number)
	}
	return l
}

func (l *life) fire(event string) {
	d := l.d
	d.Event = event
	l.hooks.Fire(d)
}

func (l *life) progress(file, quality string, done, total int64) {
	if l == nil {
		return
	}
	now := time.Now()
	l.d.File, l.d.Quality, l.d.Size = file, quality, max(total, 0)
	// Wait until small files are checked, they could be debrid messages
	if total >= 0 && total < clip {
		return
	}
	event := ""
	switch {
	case !l.started && done == 0:
		event = "started"
	case !l.started, l.paused:
		event = "resumed"
	}
	if event != "" || done < l.from {
		l.started, l.paused, l.from, l.since = true, false, done, now
	}
	if event != "" && !(l.quiet && event == "resumed") {
		l.fire(event)
	}
	if event != "" {
		l.quiet = false
	}
	// Opening the file is slow, so don't look too often
	if l.ready || !l.enough(now, done, total) || now.Sub(l.looked) < time.Second {
		return
	}
	l.looked = now
	if library.Playable(file, done) {
		l.ready = true
		l.fire("ready")
	}
}

// Work out if playback can start now without catching up with the download
func (l *life) enough(now time.Time, done, total int64) bool {
	if total < 0 {
		return done >= 50<<20
	}
	if done < min(max(total/100, 5<<20), 50<<20) {
		return false
	}
	if l.runtime == 0 {
		return true
	}
	took := now.Sub(l.since).Seconds()
	// Let the speed settle first
	return took >= 2 && float64(total-done)*took <= float64(done-l.from)*l.runtime.Seconds()
}

func (l *life) waiting() {
	if l != nil && l.started && !l.paused {
		l.paused = true
		l.fire("paused")
	}
}

func (l *life) stopped() {
	if l != nil && !l.whole {
		l.waiting()
	}
}

// Carry on from an earlier run that already had the whole file
func (l *life) reuse() {
	if l != nil {
		l.started, l.ready = true, true
	}
}

func (l *life) complete(file string) {
	if l == nil {
		return
	}
	l.whole, l.paused, l.d.File = true, false, file
	if st, err := os.Stat(file); err == nil {
		l.d.Size = st.Size()
	}
	if !l.started {
		l.started = true
		l.fire("started")
	}
	if !l.ready {
		l.ready = true
		l.fire("ready")
	}
}

func (l *life) finished(file string) {
	if l != nil {
		l.d.File = file
		l.fire("finished")
	}
}

func (l *life) failed(err error) {
	if l == nil || l.retries || errors.Is(err, download.ErrOpen) {
		return
	}
	l.gaveUp(err)
}

func (l *life) gaveUp(err error) {
	l.d.Error = err.Error()
	l.fire("failed")
}
