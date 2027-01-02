package job

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/download"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/lang"
	"github.com/caelen-cater/iris/internal/library"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/notice"
	"github.com/caelen-cater/iris/internal/source"
	"github.com/caelen-cater/iris/internal/throttle"
	"github.com/caelen-cater/iris/internal/torrent"
	"github.com/caelen-cater/iris/internal/video"
)

var (
	ErrBusy      = errors.New("already being downloaded")
	ErrNoSeasons = errors.New("films don't have seasons or episodes")
	ErrPaused    = errors.New("paused")
	ErrPending   = errors.New("your debrid service is still getting this one")
	ErrAccount   = errors.New("your debrid service refused your account, check your key and subscription")
)

// Debrid messages are smaller than this
const clip = 30 << 20

type Request struct {
	// Nomdex ID or any other it knows
	ID string
	// Empty if it isn't known yet
	Kind     nomdex.Kind
	Seasons  string
	Episodes string
	Quality  string
	Profile  string
	// Settings only for this one
	Settings map[string]string
	// Episodes to finish before the rest, nil for the setting
	Priority *int
	// Name to use if it can't be looked up
	Title string
	// Look everything up but save nothing
	DryRun bool
	// Exact path for a single file
	Output string
}

type Status int

const (
	Starting Status = iota
	Fetching
	Waiting
	Uploading
	Noted
	Saved
	Skipped
	Broken
	Planned
)

func (s Status) String() string {
	return [...]string{"start", "progress", "waiting", "upload", "note", "saved", "skipped", "failed", "plan"}[s]
}

func (s Status) Over() bool { return s >= Saved }

type Event struct {
	Status      Status
	Label       string
	Quality     string
	Note        string // Path once saved, otherwise a reason
	File        string // Where it is while downloading
	From        string // Service it's from
	To          string // Folder it's going to
	Done, Total int64
	Mirror      string   // The one it's being sent to
	Places      []string // Everywhere it ends up
	// Qualities listed for it, nil if that doesn't matter
	Available []string
}

func broken(label string, err error) Event {
	return Event{Status: Broken, Label: label, Note: err.Error(), Available: Available(err)}
}

type Runner struct {
	Cfg    config.Config
	Nomdex nomdex.Client
	Source source.Client
	Get    download.Getter
	Slots  *Slots
	// Gap between checks and total time for files a debrid service is still getting
	PendingGap, PendingFor time.Duration
	On                     func(Event)
	Hooks                  *hook.Runner
	// Something else will try again if this fails
	Retries bool
	// The resumed hook has already run
	Quiet bool
}

func New(c config.Config, on func(Event)) (*Runner, error) {
	if m := c.Missing(); len(m) > 0 {
		why := strings.Join(m, ", ") + " not set yet"
		if m[0] == "search_key" {
			why += ", get a key from nomdex.org/keys"
		}
		return nil, errors.New(why)
	}
	h, err := netx.Client(c.Proxy)
	if err != nil {
		return nil, err
	}
	if err := throttle.Shared.Set(c.SpeedLimit, c.SpeedHours); err != nil {
		return nil, err
	}
	get := download.New(h)
	if c.Proxy != "" {
		if get.Proxy, err = config.ParseProxy(c.Proxy); err != nil {
			return nil, err
		}
	}
	var mu sync.Mutex
	search := nomdex.New(c, h)
	search.Patience = 2 * time.Minute
	return &Runner{
		Cfg:        c,
		Nomdex:     search,
		Source:     source.Client{Services: c.Services, HTTP: h, Patience: 2 * time.Minute},
		Get:        get,
		Slots:      NewSlots(c.Parallel),
		PendingGap: 30 * time.Second,
		PendingFor: 20 * time.Minute,
		On: func(e Event) {
			if on != nil {
				mu.Lock()
				defer mu.Unlock()
				on(e)
			}
		},
	}, nil
}

type target struct {
	label string
	base  string
	out   string // Exact path instead of base
	to    string // Every folder it ends up in
	ep    *nomdex.Episode
	life  *life
}

type Failures struct {
	Of   int
	Errs []error
}

func (f Failures) Error() string {
	if f.Of == 1 {
		return f.Errs[0].Error()
	}
	return fmt.Sprintf("%d of %d failed, first was %v", len(f.Errs), f.Of, f.Errs[0])
}

func (f Failures) Unwrap() []error { return f.Errs }

// OnlyOpen is true if everything downloaded but some files couldn't be moved yet
func OnlyOpen(err error) bool {
	var f Failures
	if !errors.As(err, &f) {
		return errors.Is(err, download.ErrOpen)
	}
	return !slices.ContainsFunc(f.Errs, func(e error) bool { return !errors.Is(e, download.ErrOpen) })
}

func (r *Runner) Run(ctx context.Context, q Request) error {
	m := nomdex.Media{Kind: q.Kind, ID: q.ID, Title: q.Title}
	c := *r
	var err error
	if c.Cfg, err = r.Cfg.With(q.Profile); err == nil {
		c.Cfg, err = c.Cfg.Change(q.Settings)
	}
	if err == nil {
		err = c.run(ctx, q, &m)
	}
	var f Failures
	if err != nil && ctx.Err() == nil && !q.DryRun && !errors.As(err, &f) && !errors.Is(err, ErrBusy) {
		r.follow(m, nil).failed(err)
	}
	return err
}

// Fits checks it's the type that was asked for
func (q Request) Fits(m nomdex.Media) error {
	switch {
	case q.Kind == nomdex.TV && m.Kind == nomdex.Movie:
		return fmt.Errorf("%s is a film, not a show", m.Title)
	case q.Kind == nomdex.Movie && m.Kind == nomdex.TV:
		return fmt.Errorf("%s is a show, not a film", m.Title)
	case m.Kind == nomdex.Movie && q.Seasons+q.Episodes != "":
		return ErrNoSeasons
	}
	return nil
}

func (r *Runner) run(ctx context.Context, q Request, media *nomdex.Media) error {
	quality := q.Quality
	if quality == "" {
		quality = r.Cfg.Quality
	}
	want, err := r.prefs(quality)
	if err != nil {
		return err
	}
	m, err := r.Nomdex.Get(ctx, q.ID)
	if err != nil {
		return err
	}
	*media = m
	if err := q.Fits(m); err != nil {
		return err
	}
	if m.IMDB == "" {
		return fmt.Errorf("%s has no IMDb ID for %s, so your services can't be asked for it", r.Nomdex.Name(), m.Title)
	}
	if !q.DryRun {
		unlock, err := lock(m.ID)
		if err != nil {
			return err
		}
		defer unlock()
	}
	todo, err := r.targets(ctx, m, q)
	if err != nil {
		return err
	}
	var s store
	if q.Output == "" {
		if s, err = r.open(ctx, todo[0].label); err != nil {
			return err
		}
		defer s.close()
		r.settle(s, m, todo)
	}
	if todo, err = r.aired(ctx, s, m, todo); err != nil {
		return err
	}
	if q.Output != "" {
		if len(todo) != 1 {
			return errors.New("an output path only works for one film or episode")
		}
		todo[0].out = q.Output
	}
	if q.DryRun {
		return r.plan(ctx, s, m, todo, want)
	}
	for i := range todo {
		todo[i].life = r.follow(m, todo[i].ep)
	}
	errs := make([]error, len(todo))
	ctx, halt := context.WithCancelCause(ctx)
	defer halt(nil)
	try := func(i int, first bool) (fetched bool) {
		t := todo[i]
		fetched, err := r.one(ctx, s, m, t, want, first)
		if ctx.Err() != nil {
			// Whoever paused it runs the hook
			if context.Cause(ctx) != ErrPaused {
				t.life.stopped()
			}
			return false
		}
		before := errs[i]
		errs[i] = nil
		if err != nil {
			errs[i] = fmt.Errorf("%s: %w", t.label, err)
		}
		switch {
		case errors.Is(err, ErrAccount):
			halt(ErrAccount)
		case errors.Is(err, download.ErrOpen) && errors.Is(before, download.ErrOpen):
		case errors.Is(err, ErrPending), errors.Is(err, download.ErrOpen):
			r.On(Event{Status: Waiting, Label: t.label, Note: err.Error()})
		case err != nil:
			r.On(broken(t.label, err))
			t.life.failed(err)
		}
		return fetched
	}

	first := r.Cfg.Priority
	if q.Priority != nil {
		first = *q.Priority
	}
	next := 0
	if m.Kind == nomdex.TV && first > 0 {
		// Finish these one at a time before starting the rest
		r.Slots.hold(1)
		for got := 0; next < len(todo) && got < first && ctx.Err() == nil; next++ {
			if try(next, true) {
				got++
			}
		}
		r.Slots.hold(-1)
	}
	var rest []int
	for i := next; i < len(todo); i++ {
		rest = append(rest, i)
	}
	r.pool(ctx, rest, func(i int) { try(i, false) })

	// Check back on files a debrid service is still getting or another program has open
	for start := time.Now(); ; {
		var later []int
		for i, err := range errs {
			if errors.Is(err, ErrPending) || errors.Is(err, download.ErrOpen) {
				later = append(later, i)
			}
		}
		if len(later) == 0 || ctx.Err() != nil {
			break
		}
		if time.Since(start)+r.PendingGap > r.PendingFor {
			for _, i := range later {
				why := errors.Unwrap(errs[i])
				r.On(broken(todo[i].label, why))
				todo[i].life.failed(why)
			}
			break
		}
		if netx.Sleep(ctx, r.PendingGap) {
			r.pool(ctx, later, func(i int) { try(i, false) })
		}
	}
	if len(s.mirrors) > 0 {
		r.tidy(todo)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	var bad []error
	for _, err := range errs {
		if err != nil {
			bad = append(bad, err)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	f := Failures{len(todo), bad}
	if r.Retries && Final(f) {
		for i, err := range errs {
			if err != nil {
				todo[i].life.gaveUp(errors.Unwrap(err))
			}
		}
	}
	return f
}

func (r *Runner) pool(ctx context.Context, todo []int, fn func(int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(r.Slots.N, len(todo)) {
		wg.Go(func() {
			for i := range next {
				fn(i)
			}
		})
	}
	for _, i := range todo {
		if ctx.Err() != nil {
			break
		}
		next <- i
	}
	close(next)
	wg.Wait()
}

// Remove empty show folders after uploads
func (r *Runner) tidy(ts []target) {
	for _, t := range ts {
		for d := filepath.Dir(t.base); d != filepath.Clean(r.Cfg.DownloadDir) && os.Remove(d) == nil; {
			d = filepath.Dir(d)
		}
	}
}

func (r *Runner) prefs(quality string) (p source.Prefs, err error) {
	if p.Height, err = config.ParseQuality(quality); err != nil {
		return p, err
	}
	if p.Audio, err = lang.Parse(r.Cfg.Audio); err != nil {
		return p, err
	}
	if p.Subs, err = lang.Parse(r.Cfg.Subtitles); err != nil {
		return p, err
	}
	if p.HDR, err = video.ParseHDR(r.Cfg.HDR); err != nil {
		return p, err
	}
	p.Codecs, err = video.ParseCodecs(r.Cfg.Codecs)
	return p, err
}

func (r *Runner) targets(ctx context.Context, m nomdex.Media, q Request) ([]target, error) {
	dir := r.Cfg.DownloadDir
	if m.Kind == nomdex.Movie {
		return []target{{label: m.Name(), base: library.MoviePath(dir, m)}}, nil
	}
	all, err := r.Nomdex.Episodes(ctx, m.ID)
	if err != nil {
		return nil, err
	}
	if len(all) == 0 {
		return nil, fmt.Errorf("%s has no episodes for %s yet", r.Nomdex.Name(), m.Title)
	}
	seasons, err := Select("season", q.Seasons, nomdex.Seasons(all))
	if err != nil {
		return nil, err
	}
	if q.Episodes != "" && len(seasons) > 1 {
		return nil, errors.New("pick one season to choose episodes from")
	}
	var out []target
	for _, n := range seasons {
		byNum := map[int]nomdex.Episode{}
		var have []int
		for _, e := range all {
			if e.Season == n {
				byNum[e.Number] = e
				have = append(have, e.Number)
			}
		}
		nums, err := Select("episode", q.Episodes, have)
		if err != nil {
			return nil, err
		}
		for _, k := range nums {
			e := byNum[k]
			out = append(out, target{
				label: fmt.Sprintf("%s S%02dE%02d %s", m.Title, n, k, e.Name),
				base:  library.EpisodePath(dir, m, e),
				ep:    &e,
			})
		}
	}
	return out, nil
}

// Leave out episodes that aren't out yet. Lists only have the year, so some need looking up
func (r *Runner) aired(ctx context.Context, s store, m nomdex.Media, todo []target) ([]target, error) {
	now := time.Now()
	var check []int
	for i, t := range todo {
		if t.ep == nil || t.ep.Aired != "" || m.Ended || t.ep.Year > now.Year() || t.ep.Year > 0 && t.ep.Year < now.Year() {
			continue
		}
		if s.look(m, t).done() == "" {
			check = append(check, i)
		}
	}
	errs := make([]error, len(todo))
	r.pool(ctx, check, func(i int) { errs[i] = r.Nomdex.Fill(ctx, todo[i].ep) })
	if err := cmp.Or(ctx.Err(), errors.Join(errs...)); err != nil {
		return nil, err
	}
	today := now.Format(time.DateOnly)
	todo = slices.DeleteFunc(todo, func(t target) bool {
		return t.ep != nil && (t.ep.Aired > today || t.ep.Aired == "" && t.ep.Year > now.Year())
	})
	if len(todo) == 0 {
		return nil, errors.New("nothing there has aired yet")
	}
	return todo, nil
}

// Files already saved here and on each mirror
type store struct {
	local   library.Index
	mirrors []*mirror
}

func (s store) close() {
	for _, m := range s.mirrors {
		m.close()
	}
}

func (r *Runner) open(ctx context.Context, label string) (s store, err error) {
	if s.local, err = library.Scan(r.Cfg.DownloadDir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return s, err
	}
	s.mirrors, err = r.mirrors(ctx, label)
	return s, err
}

// Keep new episodes with the ones that are already there
func (r *Runner) settle(s store, m nomdex.Media, todo []target) {
	if m.Kind != nomdex.TV {
		return
	}
	at, err := filepath.Rel(r.Cfg.DownloadDir, s.local.Folder(m))
	for _, x := range s.mirrors {
		if err == nil && filepath.IsLocal(at) {
			break
		}
		at, err = filepath.FromSlash(x.has.Folder(m)), nil
	}
	if err != nil || !filepath.IsLocal(at) {
		return
	}
	for i := range todo {
		todo[i].base = library.InShow(filepath.Join(r.Cfg.DownloadDir, at), m, *todo[i].ep)
	}
}

func find(ix library.Index, m nomdex.Media, t target) (library.Entry, bool) {
	if t.ep == nil {
		return ix.Movie(m)
	}
	return ix.Episode(m, t.ep.Season, t.ep.Number)
}

func (r *Runner) one(ctx context.Context, s store, m nomdex.Media, t target, want source.Prefs, first bool) (fetched bool, err error) {
	have := s.look(m, t)
	if where := have.done(); where != "" {
		r.On(Event{Status: Skipped, Label: t.label, Note: where})
		return false, nil
	}
	if err := r.Slots.take(ctx, first); err != nil {
		return false, err
	}
	defer r.Slots.give()

	file := have.local.Path // Reuse file from a failed upload
	if have.here {
		t.life.reuse()
		t.life.complete(file)
	} else {
		folders, err := r.places(s, filepath.Dir(cmp.Or(t.out, t.base)))
		if err != nil {
			return false, err
		}
		t.to = strings.Join(folders, ", ")
		if file, err = r.fetch(ctx, m, t, want); err != nil {
			return false, err
		}
	}
	to, err := r.places(s, file)
	if err == nil && len(s.mirrors) > 0 {
		err = r.send(ctx, s, have, t.label, file)
	}
	if err != nil {
		return false, err
	}
	t.life.finished(to[0])
	r.On(ended(Saved, t.label, to))
	return true, nil
}

// Download to the folder for unfinished files, then move it into place
func (r *Runner) fetch(ctx context.Context, m nomdex.Media, t target, want source.Prefs) (string, error) {
	dir, err := r.Cfg.Unfinished()
	if err == nil {
		err = download.Folder(dir)
	}
	if err != nil {
		return "", err
	}
	work := filepath.Join(dir, filepath.Base(t.base))
	request := fmt.Sprint(want.Height, want.HDR, want.Codecs, want.Audio, want.Subs, t.base)
	// Delete ones left from before its ID changed, they can't carry on
	for _, id := range m.Old {
		download.Discard(filepath.Join(dir, strings.Replace(filepath.Base(t.base), "["+m.ID+"]", "["+id+"]", 1)))
	}
	file, ok := download.Finished(work, request)
	if ok {
		t.life.reuse()
	} else {
		r.On(Event{Status: Starting, Label: t.label, Total: -1})
		err = r.streams(ctx, m, t, want, download.Unfinished(work, request), func(st source.Stream, runtime time.Duration) (err error) {
			file, err = r.stream(ctx, st, t, want, work, request, runtime)
			return err
		})
		if err != nil {
			return "", err
		}
	}
	to := t.out
	if to == "" {
		to = t.base + filepath.Ext(file)
	}
	if err := download.Move(work, request, to); err != nil {
		if errors.Is(err, download.ErrOpen) {
			t.life.complete(file)
		}
		return "", err
	}
	t.life.complete(to)
	return to, nil
}

// Name a stream so it can be picked again to resume
func streamName(st source.Stream) string { return strings.TrimSpace(st.Text() + "\n" + st.InfoHash) }

// Ask the services and try what they have until one works
func (r *Runner) streams(ctx context.Context, m nomdex.Media, t target, want source.Prefs, last string, fn func(source.Stream, time.Duration) error) error {
	var ss []source.Stream
	var down []error
	var err error
	minutes := m.Minutes
	if t.ep == nil {
		ss, down, err = r.Source.Movie(ctx, m.IMDB)
	} else {
		if t.ep.Minutes == 0 && t.ep.ID != "" {
			// Carry on without the length
			if err := r.Nomdex.Fill(ctx, t.ep); err != nil {
				netx.Debugf("no length for %s: %v", t.label, err)
			}
		}
		minutes = t.ep.Minutes
		ss, down, err = r.Source.Episode(ctx, m.IMDB, t.ep.Season, t.ep.Number)
	}
	if errors.Is(err, source.ErrNone) {
		m := Missing{Why: err.Error(), Available: []string{}, maybe: len(down) > 0}
		if want.Height > 0 {
			m.Want = label(want.Height)
		}
		return m
	}
	if err != nil {
		return err
	}
	for _, d := range down {
		r.On(Event{Status: Noted, Label: t.label, Note: d.Error()})
	}
	want.Names = []string{m.Title}
	if t.ep != nil {
		want.Names = append(want.Names, t.ep.Name)
	}
	return r.choose(ctx, t.label, want, ss, down, last, func(st source.Stream) error {
		return fn(st, time.Duration(minutes)*time.Minute)
	})
}

// Report what would be downloaded, in order
func (r *Runner) plan(ctx context.Context, s store, m nomdex.Media, todo []target, want source.Prefs) error {
	var mu sync.Mutex
	events := make([][]Event, len(todo))
	errs := make([]error, len(todo))
	all := make([]int, len(todo))
	for i := range all {
		all[i] = i
	}
	shown := 0
	r.pool(ctx, all, func(i int) {
		quiet, notes := *r, []Event(nil)
		quiet.On = func(e Event) { notes = append(notes, e) }
		e, err := quiet.look(ctx, s, m, todo[i], want)
		if err != nil {
			e = broken(todo[i].label, err)
		}
		mu.Lock()
		defer mu.Unlock()
		events[i], errs[i] = append(notes, e), err
		for ; ctx.Err() == nil && shown < len(events) && events[shown] != nil; shown++ {
			for _, e := range events[shown] {
				r.On(e)
			}
		}
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	f := Failures{Of: len(todo)}
	for i, err := range errs {
		if err != nil {
			f.Errs = append(f.Errs, fmt.Errorf("%s: %w", todo[i].label, err))
		}
	}
	if len(f.Errs) > 0 {
		return f
	}
	return nil
}

func (r *Runner) look(ctx context.Context, s store, m nomdex.Media, t target, want source.Prefs) (Event, error) {
	have := s.look(m, t)
	if where := have.done(); where != "" {
		return Event{Status: Skipped, Label: t.label, Note: where}, nil
	}
	if have.here {
		st, err := os.Stat(have.local.Path)
		if err != nil {
			return Event{}, err
		}
		to, err := r.places(s, have.local.Path)
		e := ended(Planned, t.label, to)
		e.Total = st.Size()
		return e, err
	}
	var e Event
	err := r.streams(ctx, m, t, want, "", func(st source.Stream, runtime time.Duration) error {
		in, err := r.probe(ctx, st, t)
		if err != nil {
			return err
		}
		// Fetch small files to a temporary folder in case they're debrid messages
		if _, ok := st.Torrent(); !ok && in.Size >= 0 && in.Size < clip {
			tmp, err := os.MkdirTemp("", "iris-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(tmp)
			quiet := *r
			quiet.On = func(Event) {}
			if _, err := quiet.stream(ctx, st, t, want, filepath.Join(tmp, "clip"), "", runtime); err != nil {
				return err
			}
		}
		to := []string{t.out}
		if t.out == "" {
			if to, err = r.places(s, t.base+in.Ext); err != nil {
				return err
			}
		}
		e = ended(Planned, t.label, to)
		e.Total = in.Size
		if h := st.Height(); h > 0 {
			e.Quality = fmt.Sprintf("%dp", h)
		}
		return nil
	})
	return e, err
}

// Find the size and format without downloading or adding anything
func (r *Runner) probe(ctx context.Context, st source.Stream, t target) (download.Info, error) {
	tor, ok := st.Torrent()
	if !ok {
		return r.Get.Probe(ctx, st.URL)
	}
	return r.Get.Look(ctx, t.number(tor))
}

// Say which episode to look for in a torrent
func (t target) number(tor torrent.Torrent) torrent.Torrent {
	if t.ep != nil {
		tor.Season, tor.Episode = t.ep.Season, t.ep.Number
	}
	return tor
}

// Download from a direct link or a torrent
func (r *Runner) from(ctx context.Context, st source.Stream, t target, base string, o download.Options) (string, error) {
	tor, ok := st.Torrent()
	if !ok {
		return r.Get.Fetch(ctx, st.URL, base, o)
	}
	return r.Get.Torrent(ctx, t.number(tor), base, o)
}

func (r *Runner) stream(ctx context.Context, st source.Stream, t target, want source.Prefs, base, request string, runtime time.Duration) (string, error) {
	e := Event{Label: t.label, From: st.From, To: t.to, Total: -1}
	_, shared := st.Torrent()
	if shared {
		e.From += ", as a torrent"
	}
	if h := st.Height(); h > 0 {
		e.Quality = fmt.Sprintf("%dp", h)
	}
	if t.life != nil {
		t.life.runtime = runtime
	}
	from, ready := "", false
	// Play the right languages by default, whoever made the file picked others
	prefer := func(file string, have int64) {
		var err error
		if ready, err = library.Prefer(file, have, want.Audio, want.Subs); err != nil {
			netx.Debugf("left the default tracks alone in %s: %v", t.label, err)
		}
	}
	return r.from(ctx, st, t, base, download.Options{
		For:    request,
		Stream: streamName(st),
		Named:  func(n string) { from = n },
		Progress: func(file string, d, n int64) {
			e.Status, e.Note, e.File, e.Done, e.Total = Fetching, "", file, d, n
			// Do it early for watching now, but not to torrents while they're shared
			if !ready && !shared && d < 64<<20 {
				prefer(file, d)
			}
			r.On(e)
			t.life.progress(file, e.Quality, d, n)
		},
		Waiting: func(err error) {
			e.Status, e.Note = Waiting, err.Error()
			r.On(e)
			t.life.waiting()
		},
		Check: func(file string) error {
			n, ok, err := notice.Identify(file, from, t.label, runtime)
			if err != nil {
				return err
			}
			if !ok {
				err := rightLength(library.Duration(file), runtime)
				if st, serr := os.Stat(file); err == nil && serr == nil {
					prefer(file, st.Size())
				}
				return err
			}
			switch n.Kind {
			case notice.Pending:
				return ErrPending
			case notice.Account:
				return ErrAccount
			case notice.Removed:
				return source.ErrNone
			}
			return fmt.Errorf("the service sent a %d second message instead, see iris notices", n.Seconds)
		},
	})
}

// Stop the worker and a manual download sharing files
func lock(id string) (func(), error) {
	d, err := config.StateDir()
	if err != nil {
		return nil, err
	}
	d = filepath.Join(d, "locks")
	if err := os.MkdirAll(d, 0o700); err != nil {
		return nil, err
	}
	l := flock.New(filepath.Join(d, id))
	ok, err := l.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrBusy
	}
	return func() { l.Unlock() }, nil
}

// Shows gives the ID of every show here or on a mirror
func (r *Runner) Shows(ctx context.Context) ([]string, error) {
	s, err := r.open(ctx, "")
	if err != nil {
		return nil, err
	}
	defer s.close()
	var ids []string
	all := s.local
	for _, x := range s.mirrors {
		all = append(all, x.has...)
	}
	for _, e := range all {
		if id := e.Ask(); !e.Movie && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	return r.Nomdex.Resolve(ctx, ids)
}

type Damaged struct {
	library.Entry
	Why error
}

// Check looks for damaged files, only in one film or show if there's a title
func Check(dir, title string) ([]Damaged, error) {
	ix, err := library.Scan(dir)
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if title != "" && err == nil {
		ix, err = ix.Titled(title)
	}
	var out []Damaged
	for _, e := range ix {
		_, err := library.Verify(e.Path)
		// Skip files that just can't be opened
		if errors.Is(err, library.ErrTruncated) || errors.Is(err, library.ErrNotVideo) {
			out = append(out, Damaged{e, err})
		}
	}
	return out, err
}

// Replace a damaged file once the new one is complete
func (r *Runner) Repair(ctx context.Context, d Damaged) error {
	want, err := r.prefs(r.Cfg.Quality)
	if err != nil {
		return err
	}
	m, err := r.Nomdex.Get(ctx, d.Ask())
	if err != nil {
		return err
	}
	unlock, err := lock(m.ID)
	if err != nil {
		return err
	}
	defer unlock()
	t := target{label: filepath.Base(d.Path), base: strings.TrimSuffix(d.Path, filepath.Ext(d.Path))}
	if !d.Movie {
		t.ep = &nomdex.Episode{Season: d.Season, Number: d.Episode}
	}
	t.life = r.follow(m, t.ep)
	p, err := r.fetch(ctx, m, t, want)
	if ctx.Err() != nil {
		t.life.stopped()
		return ctx.Err()
	}
	if err != nil {
		t.life.failed(err)
		return err
	}
	if p != d.Path {
		if err := os.Remove(d.Path); err != nil {
			return err
		}
	}
	t.life.finished(p)
	r.On(Event{Status: Saved, Label: t.label, Note: "replaced"})
	return nil
}
