package job

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/library"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/remote"
)

// One mirror during a run, with the files it had at the start
type mirror struct {
	config.Mirror
	proxy string
	has   library.Index

	mu   sync.Mutex
	at   remote.Place
	used []remote.Place
}

// Connect again if it was down or the connection went quiet during a long download
func (m *mirror) connect() (remote.Place, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.at != nil && m.at.Alive() {
		return m.at, nil
	}
	p, err := remote.Open(m.Mirror, m.proxy)
	if err != nil {
		return nil, err
	}
	m.at, m.used = p, append(m.used, p)
	return p, nil
}

func (m *mirror) close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	// Something could still be uploading on an older connection until now
	for _, p := range m.used {
		p.Close()
	}
}

// Connect to every mirror and see what's there, fine as long as one of them works
func (r *Runner) mirrors(ctx context.Context, label string) ([]*mirror, error) {
	all := make([]*mirror, len(r.Cfg.Mirrors))
	errs := make([]error, len(all))
	var wg sync.WaitGroup
	for i, c := range r.Cfg.Mirrors {
		all[i] = &mirror{Mirror: c, proxy: r.Cfg.Proxy}
		wg.Go(func() {
			p, err := all[i].connect()
			if err == nil {
				all[i].has, err = p.Scan(ctx)
			}
			errs[i] = err
		})
	}
	wg.Wait()
	var down several
	for i, err := range errs {
		if err != nil {
			down = append(down, fmt.Errorf("%s: %w", all[i].Name, err))
		}
	}
	if err := ctx.Err(); err != nil || (len(down) > 0 && len(down) == len(all)) {
		for _, m := range all {
			m.close()
		}
		if err == nil {
			err = down
		}
		return nil, err
	}
	for _, err := range down {
		r.On(Event{Status: Noted, Label: label, Note: err.Error() + ", files for it stay on this computer until it's back"})
	}
	return all, nil
}

type several []error

func (e several) Unwrap() []error { return e }

func (e several) Error() string {
	var out []string
	for _, x := range e {
		out = append(out, x.Error())
	}
	return strings.Join(out, ", ")
}

// Where a file already is, and which mirrors still need it
type spread struct {
	local library.Entry
	here  bool
	on    []string
	left  []*mirror
}

func (s store) look(m nomdex.Media, t target) (p spread) {
	p.local, p.here = find(s.local, m, t)
	for _, x := range s.mirrors {
		if _, ok := find(x.has, m, t); ok {
			p.on = append(p.on, x.Name)
		} else {
			p.left = append(p.left, x)
		}
	}
	return p
}

// Done says where it is if there's nothing to do, a mirror added later doesn't get old files
func (p spread) done() string {
	switch {
	case len(p.on) > 0 && (!p.here || len(p.left) == 0):
		return "already on " + strings.Join(p.on, " and ")
	case p.here && len(p.on) == 0 && len(p.left) == 0:
		return "already have it"
	}
	return ""
}

// Send a file to each mirror that needs it, then delete it here once they all have it
func (r *Runner) send(ctx context.Context, s store, p spread, label, file string) error {
	rel, err := filepath.Rel(r.Cfg.DownloadDir, file)
	if err != nil {
		return err
	}
	var bad several
	for _, x := range p.left {
		at, err := x.connect()
		if err == nil {
			err = at.Put(ctx, file, rel, func(d, n int64) {
				r.On(Event{Status: Uploading, Label: label, Mirror: x.Name, Done: d, Total: n})
			})
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			bad = append(bad, fmt.Errorf("%s: %w", x.Name, err))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("couldn't send it to %w, so it's still at %s", bad, file)
	}
	return os.Remove(file)
}

// Work out where a file ends up
func (r *Runner) places(s store, local string) ([]string, error) {
	if len(s.mirrors) == 0 {
		return []string{local}, nil
	}
	rel, err := filepath.Rel(r.Cfg.DownloadDir, local)
	var out []string
	for _, x := range s.mirrors {
		out = append(out, remote.Address(x.Mirror, rel))
	}
	return out, err
}

func ended(s Status, label string, places []string) Event {
	return Event{Status: s, Label: label, Note: strings.Join(places, ", "), Places: places}
}
