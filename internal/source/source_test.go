package source

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caelen-cater/iris/internal/config"
)

func TestPaths(t *testing.T) {
	var path string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		w.Write([]byte(`{"streams":[{"title":"no link"},{"title":"x 720p","url":"http://a/b"}]}`))
	}))
	defer s.Close()
	c := Client{Base: s.URL, Key: "KEY", HTTP: s.Client()}
	got, err := c.Movie(context.Background(), "tt1")
	if err != nil || len(got) != 1 || path != "/realdebrid=KEY/stream/movie/tt1.json" {
		t.Errorf("%v %v %s", got, err, path)
	}
	c.Episode(context.Background(), "tt2", 4, 5)
	if path != "/realdebrid=KEY/stream/series/tt2:4:5.json" {
		t.Error(path)
	}
}

func TestErrorsHideKey(t *testing.T) {
	for _, base := range []string{"http://127.0.0.1:1", "http://bad host", "::"} {
		_, err := Client{Base: base, Key: "SECRET", HTTP: http.DefaultClient}.Movie(context.Background(), "tt1")
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: %v", base, err)
		}
	}
}

func TestNone(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"streams":[]}`))
	}))
	defer s.Close()
	_, err := Client{Base: s.URL, HTTP: s.Client()}.Movie(context.Background(), "tt1")
	if !errors.Is(err, ErrNone) {
		t.Error(err)
	}
}

func TestRank(t *testing.T) {
	for _, c := range []struct{ q, in, want string }{
		{"best", "720p,4k,unknown,1080p", "4k,1080p,720p,unknown"},
		{"720p", "4k,480p,720p a,1080p,720p b,360p", "720p a,720p b,1080p,4k,480p,360p"},
		{"1080p", "4k,480p,720p", "4k,720p,480p"},
		{"4k", "1080p,2160p", "2160p,1080p"},
	} {
		h, err := config.ParseQuality(c.q)
		if err != nil {
			t.Fatal(err)
		}
		var in []Stream
		for _, n := range strings.Split(c.in, ",") {
			in = append(in, Stream{Name: n})
		}
		var got []string
		for _, s := range Rank(in, Prefs{Height: h}) {
			got = append(got, s.Name)
		}
		if g := strings.Join(got, ","); g != c.want {
			t.Errorf("%s from %s: %s", c.q, c.in, g)
		}
	}
	if _, err := config.ParseQuality("great"); err == nil {
		t.Error("nonsense quality accepted")
	}
}

func TestRankLanguages(t *testing.T) {
	in := []Stream{
		{Name: "4k", Title: "The French Film 2160p"},
		{Name: "4k", Title: "The French Film FRENCH"},
		{Name: "1080p", Title: "The French Film English"},
		{Name: "1080p", Title: "The French Film Japanese"},
		{Name: "1080p", Title: "The French Film English, Eng Subs"},
		{Name: "720p", Title: "The French Film MULTI"},
	}
	order := func(p Prefs) (out string) {
		p.Names = []string{"The French Film"}
		for _, s := range Rank(in, p) {
			out += strings.TrimPrefix(s.Title, "The French Film ") + "|"
		}
		return
	}
	if got := order(Prefs{Audio: []string{"ja", "en"}, Subs: []string{"en"}}); got != "Japanese|English, Eng Subs|English|MULTI|2160p|FRENCH|" {
		t.Error(got)
	}
	if got := order(Prefs{}); !strings.HasPrefix(got, "2160p|FRENCH|English|") {
		t.Error(got)
	}
}

func TestRankHDRAndCodec(t *testing.T) {
	in := []Stream{
		{Name: "4k", Title: "x265"}, {Name: "4k", Title: "DV x265"}, {Name: "4k", Title: "DV HDR10 x265"},
		{Name: "4k", Title: "HDR AV1"}, {Name: "4k", Title: "x264"}, {Name: "1080p", Title: "HDR x264"},
	}
	for _, c := range []struct {
		hdr, codecs []string
		want        string
	}{
		{nil, nil, "x265|DV x265|DV HDR10 x265|HDR AV1|x264|HDR x264"},
		{[]string{"yes"}, nil, "DV x265|DV HDR10 x265|HDR AV1|x265|x264|HDR x264"},
		{[]string{"no"}, []string{"h264"}, "x264|x265|DV x265|DV HDR10 x265|HDR AV1|HDR x264"},
		// Dolby Vision alone comes last on a TV that only does HDR10
		{[]string{"hdr10"}, []string{"av1", "hevc"}, "HDR AV1|DV HDR10 x265|x265|x264|DV x265|HDR x264"},
	} {
		var got []string
		for _, s := range Rank(in, Prefs{HDR: c.hdr, Codecs: c.codecs}) {
			got = append(got, s.Title)
		}
		if g := strings.Join(got, "|"); g != c.want {
			t.Errorf("%v %v: %s", c.hdr, c.codecs, g)
		}
	}
}
