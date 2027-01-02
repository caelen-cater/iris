package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/lang"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/torrent"
	"github.com/caelen-cater/iris/internal/video"
)

var ErrNone = errors.New("not available from your services")

type Stream struct {
	Name        string `json:"name"`
	Title       string `json:"title"`
	Description string `json:"description"`
	URL         string `json:"url"`
	// Name of the service that listed it
	From string `json:"-"`
	// Only for torrents
	InfoHash string   `json:"infoHash"`
	Index    *int     `json:"fileIdx"`
	Sources  []string `json:"sources"`
	Hints    struct {
		File string `json:"filename"`
		Size int64  `json:"videoSize"`
	} `json:"behaviorHints"`
}

// Text is everything the service says about a stream
func (s Stream) Text() string {
	return strings.Join([]string{s.Name, s.Title, s.Description, s.Hints.File}, "\n")
}

// Torrent is what to download if it isn't a direct link
func (s Stream) Torrent() (torrent.Torrent, bool) {
	t, ok := torrent.Torrent{Hash: torrent.Hash(s.InfoHash), Index: -1}, true
	if t.Hash == "" {
		if t, ok = torrent.Magnet(s.URL); !ok {
			return t, false
		}
	}
	if s.Index != nil {
		t.Index = *s.Index
	}
	t.File = s.Hints.File
	for _, x := range s.Sources {
		if tr, ok := strings.CutPrefix(x, "tracker:"); ok {
			t.Trackers = append(t.Trackers, tr)
		}
	}
	return t, true
}

func (s Stream) direct() bool {
	return strings.HasPrefix(s.URL, "http://") || strings.HasPrefix(s.URL, "https://")
}

// File name at the end of the link
func (s Stream) file() string {
	if u, err := url.Parse(s.URL); err == nil {
		return path.Base(u.Path)
	}
	return ""
}

// Client asks Stremio add-ons for streams
type Client struct {
	Services []config.Service
	HTTP     *http.Client
	// How long to retry while offline
	Patience time.Duration
}

// Resource finds part of an add-on from its URL, with or without manifest.json on the end
func Resource(service, name string) string {
	base, query, asked := strings.Cut(service, "?")
	if rest, ok := strings.CutPrefix(base, "stremio://"); ok {
		base = "https://" + rest
	}
	base = strings.TrimSuffix(strings.TrimSuffix(base, "/"), "/manifest.json") + "/" + name
	if asked {
		base += "?" + query
	}
	return base
}

// Movie gives streams in the order the services are set, and which services didn't answer
func (c Client) Movie(ctx context.Context, imdb string) (found []Stream, down []error, err error) {
	return c.ask(ctx, "movies", "movie/"+imdb)
}

func (c Client) Episode(ctx context.Context, imdb string, season, ep int) (found []Stream, down []error, err error) {
	return c.ask(ctx, "tv", fmt.Sprintf("series/%s:%d:%d", imdb, season, ep))
}

func (c Client) ask(ctx context.Context, kind, id string) (found []Stream, down []error, err error) {
	var from []config.Service
	for _, s := range c.Services {
		if s.Has(kind) {
			from = append(from, s)
		}
	}
	if len(from) == 0 {
		return nil, nil, fmt.Errorf("%w, none of them are for %s", ErrNone, config.Service{For: kind}.What())
	}
	err = netx.Keep(ctx, c.Patience, func() error {
		lists, errs := make([][]Stream, len(from)), make([]error, len(from))
		var wg sync.WaitGroup
		for i, s := range from {
			wg.Go(func() { lists[i], errs[i] = c.once(ctx, s.URL, id) })
		}
		wg.Wait()
		for i, l := range lists {
			for j := range l {
				l[j].From = from[i].Name()
			}
		}
		found, down = slices.Concat(lists...), nil
		for i, err := range errs {
			if err != nil && !errors.Is(err, ErrNone) {
				down = append(down, fmt.Errorf("%s: %w", from[i].Name(), err))
			}
		}
		// Only wait for a connection if nothing could be reached
		if len(down) == len(from) {
			return errors.Join(down...)
		}
		return nil
	})
	switch {
	case ctx.Err() != nil:
		return nil, nil, ctx.Err()
	case err != nil:
		return nil, down, oneLine(down)
	case len(found) == 0 && len(down) > 0:
		return nil, down, fmt.Errorf("%w, but %w", ErrNone, oneLine(down))
	case len(found) == 0:
		return nil, nil, ErrNone
	}
	return found, down, nil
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

func oneLine(errs []error) error {
	if len(errs) == 1 {
		return errs[0]
	}
	return several(errs)
}

func (c Client) once(ctx context.Context, service, id string) ([]Stream, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", Resource(service, "stream/"+id+".json"), nil)
	if err != nil {
		return nil, errors.New("not a valid URL")
	}
	req.Header.Set("User-Agent", netx.UserAgent())
	req.Header.Set("Accept", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("can't be reached: %w", netx.Scrub(err))
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return nil, ErrNone
	}
	if res.StatusCode != http.StatusOK {
		return nil, netx.Refuse(res)
	}
	var r struct {
		Streams []Stream `json:"streams"`
	}
	if err := json.NewDecoder(res.Body).Decode(&r); err != nil {
		return nil, errors.New("sent something that isn't a stream list")
	}
	var out []Stream
	for _, s := range r.Streams {
		// Direct links win if it has both
		if s.direct() {
			s.InfoHash = ""
		}
		if _, ok := s.Torrent(); ok || s.direct() {
			out = append(out, s)
		}
	}
	switch {
	case len(r.Streams) == 0:
		return nil, ErrNone
	case len(out) == 0:
		return nil, errors.New("only has links for this that Iris can't download")
	}
	return out, nil
}

var (
	resPattern = regexp.MustCompile(`(?i)(?:\b|_)(\d{3,4})p(?:\b|_)`)
	uhdPattern = regexp.MustCompile(`(?i)\b(4k|uhd)\b`)
)

// 0 if unknown
func (s Stream) Height() int {
	for _, t := range []string{s.Name, s.Title, s.Description, s.Hints.File, s.file()} {
		if m := resPattern.FindStringSubmatch(t); m != nil {
			h, _ := strconv.Atoi(m[1])
			return h
		}
		if uhdPattern.MatchString(t) {
			return 2160
		}
	}
	return 0
}

type Prefs struct {
	Height int      // The only quality allowed, 0 for the highest
	HDR    []string // From video.ParseHDR
	Codecs []string
	Audio  []string
	Subs   []string
	// Titles to ignore when looking for languages
	Names []string
}

// Order streams by audio language, then quality, HDR, codec and subtitles, with torrents after direct links
func Rank(streams []Stream, p Prefs) []Stream {
	type scored struct {
		Stream
		key [7]int
	}
	var all []scored
	for _, s := range streams {
		h := s.Height()
		text := s.Text()
		f := lang.Find(text, p.Names...)
		k := [7]int{listed(p.Audio, f.Audio, f.Multi), 0, -h, dynamic(p.HDR, video.HDR(text)), listed(p.Codecs, video.Codecs(text), false), listed(p.Subs, f.Subs, false)}
		if h == 0 {
			k[1] = 1
		}
		if !s.direct() {
			k[6] = 1
		}
		all = append(all, scored{s, k})
	}
	slices.SortStableFunc(all, func(a, b scored) int { return slices.Compare(a.key[:], b.key[:]) })
	out := make([]Stream, len(all))
	for i, s := range all {
		out[i] = s.Stream
	}
	return out
}

// Lower is better, a format that isn't wanted is worse than no HDR
func dynamic(want, have []string) int {
	switch {
	case slices.Equal(want, []string{"yes"}):
		if len(have) == 0 {
			return 1
		}
		return 0
	case slices.Equal(want, []string{"no"}):
		return min(1, len(have))
	}
	return listed(want, have, false)
}

// Lower is better, not saying beats only having other languages
func listed(want, have []string, multi bool) int {
	if len(want) == 0 {
		return 0
	}
	for i, w := range want {
		if slices.Contains(have, w) {
			return i
		}
	}
	switch {
	case multi:
		return len(want)
	case len(have) == 0:
		return len(want) + 1
	}
	return len(want) + 2
}
