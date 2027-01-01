package source

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/caelen-cater/iris/internal/config"
)

func TestResource(t *testing.T) {
	for in, want := range map[string]string{
		"https://a.example/manifest.json":                     "https://a.example/X",
		"https://a.example":                                   "https://a.example/X",
		"https://a.example/":                                  "https://a.example/X",
		"stremio://a.example/b/manifest.json":                 "https://a.example/b/X",
		"http://a.example:81/k=1|q=4k,hd%7Cz/manifest.json":   "http://a.example:81/k=1|q=4k,hd%7Cz/X",
		"https://a.example/manifest.json?token=a/b":           "https://a.example/X?token=a/b",
		"https://a.example/manifest.json/extra/manifest.json": "https://a.example/manifest.json/extra/X",
	} {
		if got := Resource(in, "X"); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func serve(t *testing.T, name, body string, paths *[]string) string {
	var mu sync.Mutex
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if paths != nil {
			*paths = append(*paths, r.URL.EscapedPath())
		}
		if body == "" {
			w.WriteHeader(403)
		}
		w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s.URL + name
}

func use(urls ...string) (out []config.Service) {
	for _, u := range urls {
		out = append(out, config.Service{URL: u})
	}
	return out
}

func TestAsksEveryService(t *testing.T) {
	var paths []string
	one := serve(t, "/key=A%7CB/manifest.json", `{"streams":[{"infoHash":"abc"},{"title":"x 720p","url":"http://a/one"}]}`, &paths)
	two := serve(t, "", `{"streams":[{"description":"y 720p","url":"http://a/two"}]}`, nil)
	blocked := serve(t, "/SECRETSECRETSECRET", "", nil)
	c := Client{Services: use(one, blocked, two), HTTP: http.DefaultClient}
	got, down, err := c.Movie(context.Background(), "tt1")
	if err != nil || len(got) != 2 || got[0].URL != "http://a/one" || got[1].Height() != 720 {
		t.Errorf("%+v %v", got, err)
	}
	if len(down) != 1 || !strings.Contains(down[0].Error(), "blocked by 127.0.0.1 (403") || strings.Contains(down[0].Error(), "SECRET") {
		t.Error(down)
	}
	c.Episode(context.Background(), "tt2", 4, 5)
	if strings.Join(paths, " ") != "/key=A%7CB/stream/movie/tt1.json /key=A%7CB/stream/series/tt2:4:5.json" {
		t.Error(paths)
	}
}

func TestAsksTheRightServices(t *testing.T) {
	var films, both []string
	c := Client{HTTP: http.DefaultClient, Services: []config.Service{
		{URL: serve(t, "", `{"streams":[]}`, &films), For: "movies"},
		{URL: serve(t, "", `{"streams":[{"title":"720p","url":"http://a/x"}]}`, &both)},
	}}
	// The second has what the first doesn't
	if got, down, err := c.Movie(t.Context(), "tt1"); err != nil || len(got) != 1 || len(down) != 0 {
		t.Errorf("%+v %v %v", got, down, err)
	}
	if got, _, err := c.Episode(t.Context(), "tt1", 1, 1); err != nil || len(got) != 1 {
		t.Errorf("%+v %v", got, err)
	}
	if len(films) != 1 || len(both) != 2 {
		t.Errorf("asked for %q and %q", films, both)
	}
	c.Services = c.Services[:1]
	if _, _, err := c.Episode(t.Context(), "tt1", 1, 1); !errors.Is(err, ErrNone) || !strings.Contains(err.Error(), "none of them are for TV shows") || len(films) != 1 {
		t.Error(err)
	}
}

func TestNothingFound(t *testing.T) {
	empty, blocked := serve(t, "", `{"streams":[]}`, nil), serve(t, "", "", nil)
	torrents := serve(t, "", `{"streams":[{"infoHash":"abc"},{"url":"magnet:?x"}]}`, nil)
	for _, c := range []struct {
		services []string
		none     bool
		want     string
	}{
		{[]string{empty}, true, "not available"}, {[]string{empty, blocked}, true, "but 127.0.0.1: blocked"},
		{[]string{blocked}, false, "blocked"}, {[]string{torrents}, false, "only has links"},
		{[]string{"http://127.0.0.1:1/SECRET"}, false, "can't be reached"}, {[]string{"http://bad host/SECRET"}, false, "not a valid URL"},
	} {
		_, _, err := Client{Services: use(c.services...), HTTP: http.DefaultClient}.Movie(context.Background(), "tt1")
		if err == nil || errors.Is(err, ErrNone) != c.none || !strings.Contains(err.Error(), c.want) || strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "\n") {
			t.Errorf("%s: %v", c.want, err)
		}
	}
}

func TestHeight(t *testing.T) {
	for _, c := range []struct {
		s    Stream
		want int
	}{
		{Stream{Name: "4K"}, 2160}, {Stream{Name: "Add-on", Title: "Film 1080p"}, 1080}, {Stream{Description: "Film_720p_x"}, 720},
		{Stream{Title: "Film in HD", URL: "https://a/b/Film%20%281963%29%20%5B720p%20Rip%5D.mp4?x=1080p"}, 720}, {Stream{Title: "Film"}, 0},
	} {
		if got := c.s.Height(); got != c.want {
			t.Errorf("%+v is %d", c.s, got)
		}
	}
}

func TestRank(t *testing.T) {
	var in []Stream
	for _, n := range []string{"720p", "4k", "unknown", "1080p a", "480p", "1080p b"} {
		in = append(in, Stream{Name: n})
	}
	var got []string
	for _, s := range Rank(in, Prefs{}) {
		got = append(got, s.Name)
	}
	if g := strings.Join(got, ","); g != "4k,1080p a,1080p b,720p,480p,unknown" {
		t.Error(g)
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

func TestTorrents(t *testing.T) {
	const hash = "11ea02584fa6351956f35671962ab46354d99060"
	s := serve(t, "", `{"streams":[{"name":"1080p","infoHash":"`+hash+`","fileIdx":3,"sources":["tracker:udp://a.example:1/announce","dht:`+hash+`"],"behaviorHints":{"filename":"x.mkv","videoSize":5}},
		{"name":"1080p","url":"magnet:?xt=urn:btih:`+hash+`"},{"name":"1080p","url":"http://a/both","infoHash":"`+hash+`"},{"name":"4k","infoHash":"`+hash+`"},{"name":"none"}]}`, nil)
	got, _, err := Client{Services: use(s), HTTP: http.DefaultClient}.Movie(t.Context(), "tt1")
	if err != nil || len(got) != 4 {
		t.Fatalf("%+v %v", got, err)
	}
	one, ok := got[0].Torrent()
	if !ok || one.Hash != hash || one.Index != 3 || one.File != "x.mkv" || got[0].Hints.Size != 5 || len(one.Trackers) != 1 || one.Trackers[0] != "udp://a.example:1/announce" {
		t.Errorf("%+v", one)
	}
	if two, ok := got[1].Torrent(); !ok || two.Hash != hash || two.Index != -1 {
		t.Errorf("%+v", two)
	}
	if _, ok := got[2].Torrent(); ok {
		t.Error("torrented something with a direct link")
	}
	// The best quality first, then direct links
	if r := Rank(got, Prefs{}); r[0].Name != "4k" || r[1].URL != "http://a/both" || r[2].Index == nil {
		t.Errorf("%+v", r)
	}
}
