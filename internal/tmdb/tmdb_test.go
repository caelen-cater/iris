package tmdb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/caelen-cater/iris/internal/config"
)

func TestGet(t *testing.T) {
	var auth, key string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, key = r.Header.Get("Authorization"), r.URL.Query().Get("api_key")
		switch r.URL.Path {
		case "/movie/1":
			w.Write([]byte(`{"title":"Some Film","release_date":"1968-10-01","external_ids":{"imdb_id":"tt1"}}`))
		case "/tv/2":
			w.Write([]byte(`{"name":"Some Show","first_air_date":"","seasons":[{"season_number":0},{"season_number":1}],"external_ids":{"imdb_id":"tt2"}}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	ctx := context.Background()
	c := Client{Base: s.URL, Token: "eyJabc", HTTP: s.Client()}
	m, err := c.Get(ctx, Movie, 1)
	if err != nil || !reflect.DeepEqual(m, Media{Kind: Movie, ID: 1, Title: "Some Film", Year: "1968", IMDB: "tt1"}) {
		t.Errorf("movie: %+v, %v", m, err)
	}
	if auth != "Bearer eyJabc" || key != "" {
		t.Errorf("v4 token sent as %q %q", auth, key)
	}
	c.Token = "abc123"
	m, err = c.Get(ctx, TV, 2)
	if err != nil || m.Title != "Some Show" || m.Year != "" || !reflect.DeepEqual(m.Seasons, []int{0, 1}) {
		t.Errorf("tv: %+v, %v", m, err)
	}
	if auth != "" || key != "abc123" {
		t.Errorf("v3 key sent as %q %q", auth, key)
	}
	if _, err := c.Get(ctx, Movie, 9); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing film: %v", err)
	}
}

func TestOtherServer(t *testing.T) {
	var asked []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.String()+" "+r.Header.Get("Authorization"))
		switch {
		case r.URL.Query().Get("api_key") == "bad":
			w.WriteHeader(401)
		case r.URL.Path == "/v/search/multi":
			w.Write([]byte(`{"results":[{"id":7,"media_type":"movie","title":"Mine"}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	set := config.Config{SearchURL: s.URL + "/v/"}
	c := New(set, s.Client())
	if ms, err := c.Search(t.Context(), "mine"); err != nil || len(ms) != 1 || ms[0].ID != 7 {
		t.Errorf("%+v %v", ms, err)
	}
	if err := c.Ping(t.Context()); err != nil {
		t.Error(err)
	}
	if _, err := c.Get(t.Context(), Movie, 1); !errors.Is(err, ErrNotFound) || err.Error() != "not found on 127.0.0.1" {
		t.Error(err)
	}
	set.SearchKey = "bad"
	if err := New(set, s.Client()).Ping(t.Context()); err == nil || !strings.Contains(err.Error(), "rejected search_key") {
		t.Error(err)
	}
	if all := strings.Join(asked, "\n"); !strings.Contains(asked[0], "/v/search/multi?query=mine ") {
		t.Errorf("asked\n%s", all)
	}
	if c := New(config.Config{SearchKey: "x"}, nil); c.Base != config.TMDB || c.Token != "x" || c.Name() != "TMDB" {
		t.Errorf("%+v", c)
	}
}

func TestDetails(t *testing.T) {
	var asked string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = r.URL.Query().Get("append_to_response")
		switch r.URL.Path {
		case "/movie/1":
			w.Write([]byte(`{"title":"Film","release_date":"1968-10-04","runtime":96,"poster_path":"/p.jpg","tagline":"T","overview":"O","vote_average":7.55,"vote_count":12,
				"genres":[{"name":"Horror"},{"name":"Drama"}],"status":"Released","original_language":"en","external_ids":{"imdb_id":"tt1"},
				"credits":{"cast":[{"name":"A","character":"B"}],"crew":[{"name":"W","job":"Screenplay"},{"name":"X","job":"Gaffer"},{"name":"D","job":"Director"}]},
				"release_dates":{"results":[{"iso_3166_1":"GB","release_dates":[{"certification":"18"}]},{"iso_3166_1":"US","release_dates":[{"certification":""},{"certification":"R"}]}]}}`))
		case "/tv/2":
			w.Write([]byte(`{"name":"Show","first_air_date":"2001-01-01","number_of_episodes":9,"seasons":[{"season_number":1}],"created_by":[{"name":"C"}],"poster_path":"http://x/p.png",
				"content_ratings":{"results":[{"iso_3166_1":"US","rating":"TV-14"}]}}`))
		default:
			w.Write([]byte(`{"title":"Bare"}`))
		}
	}))
	defer s.Close()
	c := Client{Base: s.URL, HTTP: http.DefaultClient}
	d, err := c.Details(t.Context(), Movie, 1)
	if err != nil || d.Name() != "Film (1968)" || d.IMDB != "tt1" || d.Minutes != 96 || d.Poster != posters+"/p.jpg" || d.Score != 76 || d.Rated != "R" ||
		len(d.Genres) != 2 || len(d.Makers) != 2 || d.Makers[0].Name != "D" || d.Cast[0].Role != "B" || !strings.Contains(asked, "release_dates") {
		t.Errorf("%+v %v", d, err)
	}
	if d, err = c.Details(t.Context(), TV, 2); err != nil || d.Rated != "TV-14" || d.Episodes != 9 || d.Makers[0].Role != "Creator" || len(d.Seasons) != 1 || d.Poster != "http://x/p.png" || !strings.Contains(asked, "content_ratings") {
		t.Errorf("%+v %v", d, err)
	}
	if d, err = c.Details(t.Context(), Movie, 3); err != nil || d.Title != "Bare" || d.Poster != "" || d.Score != 0 {
		t.Errorf("%+v %v", d, err)
	}
}

func TestSearchByID(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/movie/1917", "/movie/5":
			w.Write([]byte(`{"title":"By ID"}`))
		case "/tv/1917":
			w.Write([]byte(`{"name":"Show by ID"}`))
		case "/tv/6":
			w.WriteHeader(500)
		case "/search/multi":
			w.Write([]byte(`{"results":[{"id":530915,"media_type":"movie","title":"1917"},{"id":1917,"media_type":"tv","name":"Show by ID"}]}`))
		default:
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	c := Client{Base: s.URL, HTTP: s.Client()}
	for q, want := range map[string]string{
		"1917": "movie 1917, tv 1917, movie 530915", "5": "movie 5, movie 530915, tv 1917", "7": "movie 530915, tv 1917",
		"0": "movie 530915, tv 1917", "007": "movie 530915, tv 1917", "99999999999999999999": "movie 530915, tv 1917", "6": "",
	} {
		ms, err := c.Search(t.Context(), q)
		var got []string
		for _, m := range ms {
			got = append(got, fmt.Sprintf("%s %d", m.Kind, m.ID))
		}
		if strings.Join(got, ", ") != want || (err != nil) != (want == "") {
			t.Errorf("%s: %q %v", q, got, err)
		}
	}
}
