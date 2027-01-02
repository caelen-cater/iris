package job

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
)

// Serve one film from a handler and log every hook
func watched(t *testing.T, file http.HandlerFunc) (*Runner, func() []string) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("IRIS_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	nomdex := fakenomdex.Handler(fakenomdex.Film(1, "Film", "1960-01-01"))
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1"):
			nomdex(w, r)
		case r.URL.Path == "/file":
			file(w, r)
		default:
			fmt.Fprintf(w, `{"streams":[{"name":"720p","url":"%s/file"}]}`, s.URL)
		}
	}))
	t.Cleanup(s.Close)
	c := config.Default()
	root := t.TempDir()
	c.DownloadDir, c.Services, c.SearchKey = filepath.Join(root, "library"), []config.Service{{URL: s.URL + "/manifest.json"}}, fakenomdex.Key
	log := filepath.Join(root, "log")
	c.Hooks = map[string][]string{}
	for _, e := range config.HookEvents {
		c.Hooks[e] = []string{`printf '%s %s %s\n' "$IRIS_EVENT" "$(basename "$(dirname "$IRIS_FILE")")" "$IRIS_ERROR" >> ` + log}
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	r, err := New(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Nomdex.Base = s.URL + "/v1"
	r.Nomdex.Patience, r.Source.Patience = 0, 0
	r.Get.Wait = time.Millisecond
	r.Hooks = hook.New(func(s string) { t.Error(s) })
	return r, func() []string {
		r.Hooks.Wait()
		b, _ := os.ReadFile(log)
		os.Remove(log)
		var out []string
		for l := range strings.Lines(string(b)) {
			out = append(out, strings.TrimSpace(l))
		}
		return out
	}
}

func big(indexFirst bool) []byte {
	const n = 40 << 20
	data := append(binary.BigEndian.AppendUint32(nil, n+8), "mdat"...)
	data = append(data, make([]byte, n)...)
	index := []byte("\x00\x00\x00\x08moov")
	b := []byte("\x00\x00\x00\x10ftypisom\x00\x00\x00\x00")
	if indexFirst {
		return append(append(b, index...), data...)
	}
	return append(append(b, data...), index...)
}

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestHooksThroughADrop(t *testing.T) {
	for _, first := range []bool{true, false} {
		body, hits := big(first), 0
		r, log := watched(t, func(w http.ResponseWriter, r *http.Request) {
			if hits++; hits == 1 {
				w.Header().Set("Content-Length", fmt.Sprint(len(body)))
				w.Write(body[:len(body)/2])
				panic(http.ErrAbortHandler)
			}
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
		})
		if err := r.Run(context.Background(), Request{Kind: nomdex.Movie, ID: fakenomdex.ID(1)}); err != nil {
			t.Fatal(err)
		}
		if first {
			same(t, log(), "started Downloading", "ready Downloading", "paused Downloading", "resumed Downloading", "finished Film (1960) [fake0001]")
		} else {
			same(t, log(), "started Downloading", "paused Downloading", "resumed Downloading", "ready Film (1960) [fake0001]", "finished Film (1960) [fake0001]")
		}
		es, _ := os.ReadDir(filepath.Join(filepath.Dir(r.Cfg.DownloadDir), "Downloading"))
		if len(es) != 1 || es[0].Name() != ".ignore" {
			t.Errorf("left behind %v", es)
		}
	}
}

func TestStoppedThenCarriesOn(t *testing.T) {
	body := big(true)
	var ranges []string
	r, log := watched(t, func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		if len(ranges) == 1 {
			w.Header().Set("Content-Length", fmt.Sprint(len(body)))
			w.Write(body[:len(body)/2])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r.On = func(e Event) {
		if e.Done >= int64(len(body)/2) {
			stop()
		}
	}
	if err := r.Run(ctx, Request{Kind: nomdex.Movie, ID: fakenomdex.ID(1)}); err != context.Canceled {
		t.Fatal(err)
	}
	if got := log(); got[0] != "started Downloading" || got[len(got)-1] != "paused Downloading" {
		t.Errorf("%q", got)
	}
	// An unfinished file shouldn't look downloaded
	if _, err := os.Stat(r.Cfg.DownloadDir); err == nil {
		t.Error("something is in the library already")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(r.Cfg.DownloadDir), "Downloading", "Film (1960) [fake0001].mp4")); err != nil {
		t.Error("can't be watched under its real name:", err)
	}
	// Left from when it had a TMDB ID
	unfinished := filepath.Join(filepath.Dir(r.Cfg.DownloadDir), "Downloading")
	for _, f := range []string{"Film (1960) [1].mp4", "Film (1960) [2].mp4"} {
		os.WriteFile(filepath.Join(unfinished, f), body[:9], 0o644)
		os.WriteFile(filepath.Join(unfinished, "."+strings.TrimSuffix(f, ".mp4")+".json"), []byte(`{"size":99,"ext":".mp4"}`), 0o644)
	}
	r.On = func(Event) {}
	if err := r.Run(context.Background(), Request{Kind: nomdex.Movie, ID: fakenomdex.ID(1)}); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(unfinished, "Film*")); len(left) != 1 || filepath.Base(left[0]) != "Film (1960) [2].mp4" {
		t.Errorf("left %q", left)
	}
	if got := log(); got[0] != "resumed Downloading" || got[len(got)-1] != "finished Film (1960) [fake0001]" {
		t.Errorf("%q", got)
	}
	if len(ranges) != 2 || ranges[1] == "" {
		t.Errorf("started over: %q", ranges)
	}
	if got, _ := os.ReadFile(filepath.Join(r.Cfg.DownloadDir, "Movies", "Film (1960) [fake0001]", "Film (1960) [fake0001].mp4")); !bytes.Equal(got, body) {
		t.Error("file came out wrong")
	}
}

func TestEnoughToWatch(t *testing.T) {
	now := time.Now()
	const gb = 1 << 30
	for name, c := range map[string]struct {
		done, total int64
		took        time.Duration
		runtime     time.Duration
		want        bool
	}{
		"nothing yet":        {1 << 20, gb, 10 * time.Second, time.Hour, false},
		"fast enough":        {100 << 20, gb, 60 * time.Second, time.Hour, true},
		"would catch up":     {20 << 20, gb, 600 * time.Second, time.Hour, false},
		"slow but far along": {900 << 20, gb, 9000 * time.Second, time.Hour, true},
		"speed not known":    {100 << 20, gb, time.Second, time.Hour, false},
		"length not known":   {20 << 20, gb, 0, 0, true},
		"size not known":     {60 << 20, -1, 0, time.Hour, true},
	} {
		l := &life{since: now.Add(-c.took), runtime: c.runtime}
		if got := l.enough(now, c.done, c.total); got != c.want {
			t.Errorf("%s: %t", name, got)
		}
	}
}

func TestFailedOnlyWhenGivingUp(t *testing.T) {
	r, log := watched(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) })
	for _, retries := range []bool{true, false} {
		r.Retries = retries
		for _, id := range []int{1, 9} {
			if err := r.Run(context.Background(), Request{Kind: nomdex.Movie, ID: fakenomdex.ID(id)}); err == nil {
				t.Error("should fail")
			}
		}
		got := log()
		if retries {
			same(t, got)
		} else if len(got) != 2 || !strings.Contains(strings.Join(got, " "), "blocked by 127.0.0.1") || !strings.HasPrefix(got[1], "failed") {
			t.Errorf("%q", got)
		}
	}
}
