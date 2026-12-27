package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/caelen-cater/iris/internal/lang"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/video"
)

var ErrNone = errors.New("not available from your service")

type Stream struct {
	Name  string `json:"name"`
	Title string `json:"title"`
	URL   string `json:"url"`
}

type Client struct {
	Base string
	Key  string
	HTTP *http.Client
	// How long to retry while offline
	Patience time.Duration
}

func (c Client) Movie(ctx context.Context, imdb string) ([]Stream, error) {
	return c.get(ctx, "movie", imdb)
}

func (c Client) Episode(ctx context.Context, imdb string, season, ep int) ([]Stream, error) {
	return c.get(ctx, "series", fmt.Sprintf("%s:%d:%d", imdb, season, ep))
}

func (c Client) get(ctx context.Context, kind, id string) (out []Stream, err error) {
	err = netx.Keep(ctx, c.Patience, func() error {
		out, err = c.once(ctx, kind, id)
		return err
	})
	return out, err
}

func (c Client) once(ctx context.Context, kind, id string) ([]Stream, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	u := fmt.Sprintf("%s/realdebrid=%s/stream/%s/%s.json", c.Base, c.Key, kind, id)
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return nil, errors.New("service_url is not a valid URL")
	}
	req.Header.Set("User-Agent", netx.UserAgent())
	req.Header.Set("Accept", "application/json")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("can't reach your service: %w", netx.Scrub(err))
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return nil, ErrNone
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("service returned %s", res.Status)
	}
	var r struct {
		Streams []Stream `json:"streams"`
	}
	if err := json.NewDecoder(res.Body).Decode(&r); err != nil {
		return nil, errors.New("service sent something that isn't a stream list")
	}
	var out []Stream
	for _, s := range r.Streams {
		if s.URL != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil, ErrNone
	}
	return out, nil
}

var (
	resPattern = regexp.MustCompile(`(?i)\b(\d{3,4})p\b`)
	uhdPattern = regexp.MustCompile(`(?i)\b(4k|uhd)\b`)
)

// 0 if unknown
func (s Stream) Height() int {
	for _, t := range []string{s.Name, s.Title} {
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
	Height int      // 0 means best available
	HDR    []string // From video.ParseHDR
	Codecs []string
	Audio  []string
	Subs   []string
	// Titles to ignore when looking for languages
	Names []string
}

// Order streams by audio language, then quality, HDR, codec and subtitles
func Rank(streams []Stream, p Prefs) []Stream {
	type scored struct {
		Stream
		key [6]int
	}
	var all []scored
	for _, s := range streams {
		h := s.Height()
		text := s.Name + "\n" + s.Title
		f := lang.Find(text, p.Names...)
		k := [6]int{listed(p.Audio, f.Audio, f.Multi), 0, -h, dynamic(p.HDR, video.HDR(text)), listed(p.Codecs, video.Codecs(text), false), listed(p.Subs, f.Subs, false)}
		// Go up from the preferred quality before going down
		switch {
		case h == 0:
			k[1] = 2
		case p.Height > 0 && h < p.Height:
			k[1] = 1
		case p.Height > 0:
			k[2] = h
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
