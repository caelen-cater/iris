package tmdb

import (
	"context"
	"errors"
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
