package nomdex_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/config"
	. "github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
)

func serve(t *testing.T, h http.HandlerFunc) Client {
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return Client{Base: s.URL + "/v1", Key: fakenomdex.Key, HTTP: s.Client()}
}

func TestGet(t *testing.T) {
	c := serve(t, fakenomdex.Handler(
		fakenomdex.Film(1, "Some Film", "1968-10-01").With(fakenomdex.Entry{"duration_seconds": 5760, "merged_ids": []string{"0xd1d777"}}),
		fakenomdex.Show(2, "Some Show", fakenomdex.Episode(0, 1, "Special", "1990"), fakenomdex.Episode(1, 1, "One", "1991-01-01"), fakenomdex.Episode(1, 2, "Two", "1992-01-01"),
			fakenomdex.Episode(3, 1, "Three", ""), fakenomdex.Episode(3, 2, "No number", "").With(fakenomdex.Entry{"episode_number": nil})).With(fakenomdex.Entry{"status": "ended"}),
		fakenomdex.Film(3, "Some Films", "").With(fakenomdex.Entry{"kind": "series"}),
		fakenomdex.Film(4, "Song", "").With(fakenomdex.Entry{"type": "music", "kind": "track"}),
		fakenomdex.Film(5, "Nasty", "").With(fakenomdex.Entry{"id": "../../up"}),
	))
	want := Media{Kind: Movie, ID: "fake0001", Title: "Some Film", Year: "1968", IMDB: "tt1", TMDB: 1, Minutes: 96, Old: []string{"1", "0xd1d777"}}
	for _, id := range []string{"fake0001", "FAKE0001", "tt1", "tmdb:movie:1", "0xd1d777"} {
		if m, err := c.Get(t.Context(), id); err != nil || !reflect.DeepEqual(m, want) {
			t.Errorf("%s: %+v %v", id, m, err)
		}
	}
	m, err := c.Get(t.Context(), "fake0002")
	if err != nil || m.Kind != TV || m.Year != "" || !m.Ended || m.TMDB != 2 {
		t.Errorf("%+v %v", m, err)
	}
	eps, err := c.Episodes(t.Context(), "fake0002")
	if err != nil || len(eps) != 4 || eps[2].Name != "Two" || eps[2].Year != 1992 || eps[2].Aired != "" || !reflect.DeepEqual(Seasons(eps), []int{0, 1, 3}) {
		t.Errorf("%+v %v", eps, err)
	}
	if err := c.Fill(t.Context(), &eps[2]); err != nil || eps[2].Aired != "1992-01-01" {
		t.Errorf("%+v %v", eps[2], err)
	}
	for id, say := range map[string]string{"fake0009": "not found on Nomdex", "ep02x001": "One is part of Some Show, use the ID of the show, fake0002", "fake0003": "set of films", "fake0004": "only films and shows", "tmdb:movie:5": "isn't a Nomdex ID", "12": "invalid_id"} {
		if m, err := c.Get(t.Context(), id); err == nil || !strings.Contains(err.Error(), say) {
			t.Errorf("%s: %+v %v", id, m, err)
		}
	}
}

func TestSearch(t *testing.T) {
	c := serve(t, fakenomdex.Handler(
		fakenomdex.Film(530915, "1917", "2019-12-25").With(fakenomdex.Entry{"id": "f11m1917", "external_ids": map[string][]string{"imdb": {"tt0530915"}, "tmdb": {"movie:530915"}}}), fakenomdex.Show(1917, "Some Show"), fakenomdex.Film(1917, "By ID", "").With(fakenomdex.Entry{"id": "by1d1917"}),
		fakenomdex.Film(5, "Set", "").With(fakenomdex.Entry{"kind": "series"}), fakenomdex.Film(6, "f11m1917 explained", ""),
	))
	for q, want := range map[string]string{
		"some": "tv fake1917", "1917": "movie by1d1917, tv fake1917, movie f11m1917, movie fake0006", "tt0530915": "movie f11m1917", "tt0000009": "", "set": "", "nothing": "",
		"f11m1917": "movie f11m1917, movie fake0006", "tmdb:movie:530915": "movie f11m1917", " F11M1917 ": "movie f11m1917, movie fake0006", "tmdb:tv:9": "", "007": "",
	} {
		ms, err := c.Search(t.Context(), q)
		var got []string
		for _, m := range ms {
			got = append(got, fmt.Sprintf("%s %s", m.Kind, m.ID))
		}
		if strings.Join(got, ", ") != want || err != nil {
			t.Errorf("%s: %q %v", q, got, err)
		}
	}
	ids, err := c.Resolve(t.Context(), []string{"tmdb:tv:1917", "tt99", "fake1917", "tmdb:movie:6"})
	if err != nil || strings.Join(ids, " ") != "fake1917 tt99 fake0006" {
		t.Errorf("%v %v", ids, err)
	}
}

func TestDetails(t *testing.T) {
	credit := func(name, role, detail string) map[string]any {
		return map[string]any{"creator": map[string]string{"name": name}, "role": role, "detail": detail}
	}
	film := fakenomdex.Film(1, "Film", "1968-10-04").With(fakenomdex.Entry{
		"duration_seconds": 5760, "genres": []string{"horror", "drama"},
		"image":       map[string]any{"url": "https://img.example/a.webp"},
		"description": map[string]any{"text": "O", "source_url": "https://en.wikipedia.org/wiki/Film"},
		"credits":     []any{credit("W", "writer", ""), credit("X", "editor", ""), credit("D", "director", ""), credit("D", "writer", ""), credit("A", "actor", "B")},
	})
	bare := fakenomdex.Show(2, "Bare", fakenomdex.Episode(1, 1, "", "")).With(fakenomdex.Entry{"image": nil, "description": nil, "credits": []any{}, "episode_count": 9})
	var waits []string
	h := fakenomdex.Handler(film, bare)
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		waits = append(waits, r.Header.Get("Prefer"))
		h(w, r)
	})
	d, err := c.Details(t.Context(), "fake0001")
	if err != nil || d.Name() != "Film (1968)" || d.Minutes != 96 || d.Poster != "https://img.example/a.webp?w=384" || d.Source != "https://en.wikipedia.org/wiki/Film" ||
		len(d.Genres) != 2 || !reflect.DeepEqual(d.Makers, []Person{{"D", "director, writer"}, {"W", "writer"}}) || !reflect.DeepEqual(d.Cast, []Person{{"A", "B"}}) {
		t.Errorf("%+v %v", d, err)
	}
	if d, err = c.Details(t.Context(), "fake0002"); err != nil || d.Poster != "" || d.Overview != "" || d.Episodes != 9 || len(d.Seasons) != 1 {
		t.Errorf("%+v %v", d, err)
	}
	c.Get(t.Context(), "fake0001")
	// Only wait for a picture when it's going to be shown
	if waits[0] != "" || waits[len(waits)-1] != "wait=0" {
		t.Errorf("%q", waits)
	}
}

func TestProblems(t *testing.T) {
	type answer struct {
		status int
		body   string
	}
	var send answer
	asked := 0
	c := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		asked++
		if send.status == 429 {
			w.Header().Set("Retry-After", "7")
		}
		w.WriteHeader(send.status)
		io.WriteString(w, send.body)
	})
	for _, x := range []struct {
		answer
		want string
	}{
		{answer{401, `{"error":{"code":"invalid_api_key"}}`}, "Nomdex rejected search_key"},
		{answer{404, `{"error":{"code":"adult_hidden"}}`}, "Nomdex hides it because it's adult"},
		{answer{410, `{"error":{"code":"gone"}}`}, "not found on Nomdex"},
		{answer{404, `<html>`}, "not found on Nomdex"},
		{answer{400, "{\"error\":{\"code\":\"invalid_id\",\"message\":\"12 is a\\n\\u001b[31mnumber\"}}"}, "Nomdex said: 12 is a [31mnumber"},
		{answer{429, ``}, "too many searches on Nomdex, try again in 7 seconds"},
		{answer{503, ``}, "127.0.0.1 returned 503 Service Unavailable"},
		{answer{403, ``}, "blocked by 127.0.0.1 (403 Forbidden)"},
		{answer{200, `<html>`}, "Nomdex didn't answer like Nomdex does"},
	} {
		send = x.answer
		if _, err := c.Get(t.Context(), "x"); err == nil || err.Error() != x.want {
			t.Errorf("%d: %v", x.status, err)
		}
	}
	send = answer{400, `{"error":{"code":"invalid_id","message":"No"}}`}
	var bad BadID
	if _, err := c.Get(t.Context(), "x"); !errors.As(err, &bad) {
		t.Error(err)
	}
	// Wait and try again when there's time for it
	asked = 0
	h := fakenomdex.Handler(fakenomdex.Film(1, "Film", ""))
	c = serve(t, func(w http.ResponseWriter, r *http.Request) {
		if asked++; asked == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		h(w, r)
	})
	c.Patience = 3 * time.Second
	if m, err := c.Get(t.Context(), "fake0001"); err != nil || m.Title != "Film" || asked != 2 {
		t.Errorf("%+v %v after %d", m, err, asked)
	}
}

func TestOtherServer(t *testing.T) {
	var keys []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		keys = append(keys, r.Header.Get("Authorization"))
		switch r.URL.Path {
		case "/v":
			json.NewEncoder(w).Encode(map[string]any{"object": "server", "levels": []string{"search"}, "key": "none"})
		case "/old":
			io.WriteString(w, `{"success":true}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	c := New(config.Config{SearchURL: s.URL + "/v/", SearchKey: "mine"}, s.Client())
	if got, err := c.Server(t.Context()); err != nil || got.Key != "none" || len(got.Levels) != 1 || keys[0] != "" {
		t.Errorf("%+v %v, sent %q", got, err, keys)
	}
	if _, err := c.Get(t.Context(), "x"); !errors.Is(err, ErrNotFound) || err.Error() != "not found on 127.0.0.1" || keys[1] != "Bearer mine" {
		t.Error(err, keys)
	}
	for _, path := range []string{"/old", "/gone"} {
		if _, err := New(config.Config{SearchURL: s.URL + path}, s.Client()).Server(t.Context()); err == nil || err.Error() != "127.0.0.1 isn't Nomdex compatible" {
			t.Error(path, err)
		}
	}
	if c := New(config.Config{SearchKey: "ndx_x"}, nil); c.Base != config.Nomdex || c.Key != "ndx_x" || c.Name() != "Nomdex" {
		t.Errorf("%+v", c)
	}
}

func TestIsID(t *testing.T) {
	for s, want := range map[string]bool{"k7m2x9qa": true, "1p9qs3jb": true, "K7M2X9QA": false, "12345678": false, "unseenvr": false, "q1234567": false, "k7m2x9q": false, "k7m2x9ql": false, "../../up": false} {
		if IsID(s) != want {
			t.Error(s)
		}
	}
}
