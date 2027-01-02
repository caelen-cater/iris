package job

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
	"github.com/caelen-cater/iris/internal/notice"
	"github.com/caelen-cater/iris/internal/source"
)

// Serve a two minute film with real clips standing in for debrid messages
func film(t *testing.T, minutes int, streams func(url string) string) (*Runner, map[string]string) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	dir := t.TempDir()
	for name, secs := range map[string]string{"film.mkv": "120", "other.mkv": "200", "clip_a.mp4": "5", "clip_b.mp4": "6", "downloading.mp4": "7", "failed_access.mp4": "8"} {
		out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=d="+secs+":s=64x64:r=5", filepath.Join(dir, name)).CombinedOutput()
		if err != nil {
			t.Fatalf("%s", out)
		}
	}
	files := map[string]string{}
	nomdex := fakenomdex.Handler(fakenomdex.Film(1, "Film", "").With(fakenomdex.Entry{"duration_seconds": minutes * 60}))
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasPrefix(p, "/v1"):
			nomdex(w, r)
		case strings.HasPrefix(p, "/go/"):
			name := p[4:]
			if to := files[name]; to != "" {
				name = to
			}
			http.Redirect(w, r, "/files/"+name, http.StatusFound)
		case strings.HasPrefix(p, "/files/"):
			http.ServeFile(w, r, filepath.Join(dir, p[7:]))
		default:
			w.Write([]byte(streams(s.URL + "/go/")))
		}
	}))
	t.Cleanup(s.Close)
	c := config.Default()
	c.DownloadDir, c.Services, c.SearchKey, c.Quality = t.TempDir(), []config.Service{{URL: s.URL + "/manifest.json"}}, fakenomdex.Key, "720p"
	r, err := New(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Nomdex.Base = s.URL + "/v1"
	r.PendingGap, r.PendingFor = 20*time.Millisecond, 2*time.Second
	return r, files
}

func one(name string) func(string) string {
	return func(u string) string { return `{"streams":[{"name":"720p","url":"` + u + name + `"}]}` }
}

func TestRemovedMovesToNextQuality(t *testing.T) {
	r, _ := film(t, 2, func(u string) string {
		return `{"streams":[{"name":"720p","url":"` + u + `film.mkv"},{"name":"1080p","url":"` + u + `clip_a.mp4"}]}`
	})
	r.Cfg.Quality = "best"
	var got string
	var notes []string
	r.On = func(e Event) {
		switch e.Status {
		case Fetching:
			got = e.Quality
		case Noted:
			notes = append(notes, e.Note)
		}
	}
	if err := r.Run(context.Background(), Request{Kind: nomdex.Movie, ID: fakenomdex.ID(1)}); err != nil || got != "720p" {
		t.Fatalf("got %s, %v", got, err)
	}
	if len(notes) != 2 || notes[0] != "skipped 2160p: it doesn't exist" || !strings.HasPrefix(notes[1], "skipped 1080p: the service sent a 5 second message") {
		t.Errorf("%q", notes)
	}
	es, _ := filepath.Glob(filepath.Join(r.Cfg.DownloadDir, "*", "*", "*"))
	if len(es) != 1 || filepath.Base(es[0]) != "Film [fake0001].mkv" {
		t.Errorf("library has %v", es)
	}
}

func TestLabelledClip(t *testing.T) {
	r, _ := film(t, 2, one("clip_b.mp4"))
	run := func() error { return r.Run(context.Background(), Request{Kind: nomdex.Movie, ID: fakenomdex.ID(1)}) }
	if err := run(); err == nil || !strings.Contains(err.Error(), "6 second message") {
		t.Errorf("new clip: %v", err)
	}
	ns, err := notice.List()
	if err != nil || len(ns) != 1 || ns[0].Kind != notice.Unknown {
		t.Fatalf("%+v %v", ns, err)
	}
	for kind, want := range map[notice.Kind]error{notice.Removed: source.ErrNone, notice.Account: ErrAccount} {
		if _, err := notice.Set(ns[0].Hash[:8], kind); err != nil {
			t.Fatal(err)
		}
		if err := run(); !errors.Is(err, want) {
			t.Errorf("%s: %v", kind, err)
		}
	}
}

func TestPendingChecksBack(t *testing.T) {
	r, files := film(t, 2, one("x"))
	files["x"] = "downloading.mp4"
	waits := 0
	r.On = func(e Event) {
		if e.Status == Waiting {
			if waits++; waits == 3 {
				files["x"] = "film.mkv"
			}
		}
	}
	if err := r.Run(context.Background(), Request{Kind: nomdex.Movie, ID: fakenomdex.ID(1)}); err != nil || waits != 3 {
		t.Errorf("after %d waits: %v", waits, err)
	}
	r.Cfg.DownloadDir, files["x"], r.PendingFor = t.TempDir(), "downloading.mp4", 50*time.Millisecond
	if err := r.Run(context.Background(), Request{Kind: nomdex.Movie, ID: fakenomdex.ID(1)}); !errors.Is(err, ErrPending) {
		t.Errorf("never arrives: %v", err)
	}
}

func TestAccountStops(t *testing.T) {
	r, _ := film(t, 2, one("failed_access.mp4"))
	if err := r.Run(context.Background(), Request{Kind: nomdex.Movie, ID: fakenomdex.ID(1)}); err != ErrAccount {
		t.Error(err)
	}
}

func TestRealShortFilmIsKept(t *testing.T) {
	r, _ := film(t, 2, one("film.mkv"))
	if err := r.Run(context.Background(), Request{Kind: nomdex.Movie, ID: fakenomdex.ID(1)}); err != nil {
		t.Error(err)
	}
}

func TestWrongVideo(t *testing.T) {
	r, _ := film(t, 75, one("other.mkv"))
	err := r.Run(context.Background(), Request{Kind: nomdex.Movie, ID: fakenomdex.ID(1)})
	if err == nil || !strings.Contains(err.Error(), "wrong video, 3 minutes long instead of 75") || !Final(err) {
		t.Error(err)
	}
	if es, _ := os.ReadDir(r.Cfg.DownloadDir); len(es) != 0 {
		t.Errorf("library has %v", es)
	}
}
