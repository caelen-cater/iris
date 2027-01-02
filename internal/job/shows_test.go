package job

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
)

// Serve these and remember which episodes were looked up
func known(t *testing.T, entries ...fakenomdex.Entry) (*Runner, func() []string) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	answer := fakenomdex.Handler(entries...)
	rec := &record{}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if id, ok := strings.CutPrefix(r.URL.Path, "/v1/entries/ep"); ok {
			rec.mu.Lock()
			rec.order = append(rec.order, "ep"+id)
			rec.mu.Unlock()
		}
		answer(w, r)
	}))
	t.Cleanup(s.Close)
	c := config.Default()
	c.DownloadDir, c.Services, c.SearchKey = t.TempDir(), []config.Service{{URL: s.URL}}, fakenomdex.Key
	r, err := New(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Nomdex.Base = s.URL + "/v1"
	return r, func() []string {
		got, _ := rec.take()
		slices.Sort(got)
		return got
	}
}

func put(t *testing.T, r *Runner, names ...string) {
	for _, n := range names {
		p := filepath.Join(r.Cfg.DownloadDir, n)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOnlyAired(t *testing.T) {
	now := time.Now()
	year, day := now.Format("2006"), func(n int) string { return now.AddDate(0, 0, n).Format(time.DateOnly) }
	old := fakenomdex.Episode(1, 1, "a", "1990-01-01")
	out := fakenomdex.Episode(1, 2, "b", day(0)).With(fakenomdex.Entry{"year": now.Year()})
	have := fakenomdex.Episode(1, 3, "c", day(0)).With(fakenomdex.Entry{"year": now.Year()})
	soon := fakenomdex.Episode(1, 4, "d", day(1)).With(fakenomdex.Entry{"year": now.Year()})
	unsure := fakenomdex.Episode(1, 5, "e", "").With(fakenomdex.Entry{"release_date": year, "year": now.Year()})
	later := fakenomdex.Episode(1, 6, "f", "2999-01-01")
	undated := fakenomdex.Episode(1, 7, "g", "")
	r, asked := known(t, fakenomdex.Show(1, "Show", old, out, have, soon, unsure, later, undated), fakenomdex.Show(2, "Ended", fakenomdex.Episode(1, 1, "a", "")).With(fakenomdex.Entry{"status": "ended"}),
		fakenomdex.Show(3, "Not out", fakenomdex.Episode(1, 1, "a", "2999-01-01")))
	put(t, r, "TV Shows/Show [1]/Season 1/Show - S01E03 - c [1].mkv")
	check := func(id int) (got []int, err error) {
		m, err := r.Nomdex.Get(t.Context(), fakenomdex.ID(id))
		if err != nil {
			t.Fatal(err)
		}
		s, err := r.open(t.Context(), "x")
		if err != nil {
			t.Fatal(err)
		}
		defer s.close()
		todo, err := r.targets(t.Context(), m, Request{})
		if err != nil {
			t.Fatal(err)
		}
		todo, err = r.aired(t.Context(), s, m, todo)
		for _, x := range todo {
			got = append(got, x.ep.Number)
		}
		return got, err
	}
	got, err := check(1)
	if fmt.Sprint(got) != "[1 2 3 5 7]" || err != nil {
		t.Errorf("%v %v", got, err)
	}
	// Look up as few as possible
	if ids := asked(); fmt.Sprint(ids) != "[ep01x001 ep01x003 ep01x004 ep01x006]" {
		t.Errorf("asked about %v", ids)
	}
	if got, err := check(2); fmt.Sprint(got) != "[1]" || err != nil || len(asked()) != 0 {
		t.Errorf("%v %v", got, err)
	}
	if got, err := check(3); err == nil || !strings.Contains(err.Error(), "aired yet") {
		t.Errorf("%v %v", got, err)
	}
}

func TestShowsWithOldIDs(t *testing.T) {
	r, _ := known(t, fakenomdex.Show(1, "One", fakenomdex.Episode(1, 1, "a", "1990-01-01")), fakenomdex.Show(2, "Two"), fakenomdex.Show(3, "Three"))
	if got, err := r.Shows(t.Context()); len(got) != 0 || err != nil {
		t.Errorf("%v %v", got, err)
	}
	put(t, r, "TV Shows/One [1]/Season 1/One - S01E01 - a [1].mkv", "TV Shows/One [fake0001]/Season 1/One - S01E02 - b [fake0001].mkv", "Two [tt2]/Season 1/Two - S01E01 - a [tt2].mkv",
		"TV Shows/Three [fake0003]/Season 1/Three - S01E01 - a [fake0003].mkv", "TV Shows/Gone [99]/Season 1/Gone - S01E01 - a [99].mkv", "Movies/Film [1]/Film [1].mkv")
	got, err := r.Shows(t.Context())
	slices.Sort(got)
	if fmt.Sprint(got) != "[fake0001 fake0002 fake0003 tmdb:tv:99]" || err != nil {
		t.Errorf("%v %v", got, err)
	}
	// It's already here under its old ID
	var said []string
	r.On = func(e Event) { said = append(said, fmt.Sprint(e.Status, " ", e.Note)) }
	if err := r.Run(t.Context(), Request{ID: fakenomdex.ID(1)}); err != nil || len(said) != 1 || said[0] != "skipped already have it" {
		t.Errorf("%q %v", said, err)
	}
}

func TestWrongKind(t *testing.T) {
	r, _ := known(t, fakenomdex.Film(1, "Film", ""), fakenomdex.Show(2, "Show"), fakenomdex.Film(3, "Rare", "").With(fakenomdex.Entry{"external_ids": map[string][]string{}}))
	for _, x := range []struct {
		ask Request
		say string
	}{
		{Request{ID: fakenomdex.ID(1), Kind: nomdex.TV}, "Film is a film, not a show"},
		{Request{ID: fakenomdex.ID(2), Kind: nomdex.Movie}, "Show is a show, not a film"},
		{Request{ID: fakenomdex.ID(1), Seasons: "1"}, "films don't have seasons"},
		{Request{ID: fakenomdex.ID(2)}, "no episodes for Show yet"},
		{Request{ID: fakenomdex.ID(3)}, "no IMDb ID for Rare"},
		{Request{ID: fakenomdex.ID(9)}, "not found on"},
	} {
		if err := r.Run(context.Background(), x.ask); err == nil || !strings.Contains(err.Error(), x.say) {
			t.Errorf("%+v: %v", x.ask, err)
		}
	}
}
