package worker

import (
	"context"
	"encoding/binary"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/job"
	"github.com/caelen-cater/iris/internal/queue"
	"github.com/caelen-cater/iris/internal/tmdb"
)

var video = append(binary.BigEndian.AppendUint32([]byte("\x00\x00\x00\x10ftypisom\x00\x00\x00\x00\x00\x00\x00\x08moov"), 1008), append([]byte("mdat"), make([]byte, 1000)...)...)

// Serve film 1, leave out film 2 and half of show 3
func setup(t *testing.T) (Worker, config.Config, *int) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	files := 0
	var mu sync.Mutex
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case p == "/3/movie/1":
			w.Write([]byte(`{"title":"One","release_date":"1960-01-01","external_ids":{"imdb_id":"tt1"}}`))
		case p == "/3/movie/2":
			w.Write([]byte(`{"title":"Two","release_date":"1960-01-01","external_ids":{"imdb_id":"tt2"}}`))
		case p == "/3/movie/4":
			w.Write([]byte(`{"title":"Four","release_date":"1960-01-01","external_ids":{"imdb_id":"tt4"}}`))
		case strings.HasSuffix(p, "/movie/tt4.json"):
			w.Write([]byte(`{"streams":[{"name":"1080p","url":"` + s.URL + `/blocked"},{"name":"720p","url":"` + s.URL + `/blocked"}]}`))
		case p == "/blocked":
			w.WriteHeader(403)
		case p == "/3/tv/3":
			w.Write([]byte(`{"name":"Three","seasons":[{"season_number":0},{"season_number":1}],"external_ids":{"imdb_id":"tt3"}}`))
		case p == "/3/tv/3/season/1":
			w.Write([]byte(`{"episodes":[{"episode_number":1,"name":"A"},{"episode_number":2,"name":"B"},{"episode_number":3,"name":"C","air_date":"2999-01-01"}]}`))
		case strings.HasSuffix(p, "/movie/tt1.json"), strings.HasSuffix(p, "/tt3:1:1.json"):
			w.Write([]byte(`{"streams":[{"name":"720p","url":"` + s.URL + `/file"}]}`))
		case p == "/file":
			mu.Lock()
			files++
			mu.Unlock()
			w.Header().Set("Content-Type", "video/mp4")
			w.Write(video)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	c := config.Default()
	c.DownloadDir, c.Services, c.SearchKey = t.TempDir(), []config.Service{{URL: s.URL + "/manifest.json"}}, "t"
	q, err := queue.Open()
	if err != nil {
		t.Fatal(err)
	}
	return Worker{Queue: q, Parallel: 2, Poll: 10 * time.Millisecond, Runner: func(on func(job.Event)) (*job.Runner, error) {
		r, err := job.New(c, on)
		if err == nil {
			r.TMDB.Base = s.URL + "/3"
		}
		return r, err
	}}, c, &files
}

func TestDrain(t *testing.T) {
	w, c, files := setup(t)
	for _, it := range []queue.Item{{Kind: tmdb.Movie, TMDB: 1}, {Kind: tmdb.Movie, TMDB: 2}, {Kind: tmdb.TV, TMDB: 3}} {
		if _, err := w.Queue.Add(it); err != nil {
			t.Fatal(err)
		}
	}
	if failed, err := w.Run(context.Background(), true); err != nil || failed != 2 {
		t.Fatal(failed, err)
	}
	for _, p := range []string{"Movies/One (1960) [1]/One (1960) [1].mp4", "TV Shows/Three [3]/Season 1/Three - S01E01 - A [3].mp4"} {
		if _, err := os.Stat(filepath.Join(c.DownloadDir, p)); err != nil {
			t.Error(err)
		}
	}
	items, _ := w.Queue.Items()
	if len(items) != 2 || items[0].TMDB != 2 || items[1].TMDB != 3 {
		t.Fatalf("queue is %+v", items)
	}
	for _, it := range items {
		if !strings.Contains(it.Error, "not available") {
			t.Errorf("no reason kept: %+v", it)
		}
		if it.State != queue.Failed {
			t.Errorf("trying again won't help: %+v", it)
		}
	}
	// Fetch only what's missing
	before := *files
	w.Queue.Retry(items[1].ID)
	w.Run(context.Background(), true)
	if *files != before {
		t.Error("downloaded an episode it already had")
	}
}

func TestWatchesUntilStopped(t *testing.T) {
	w, _, _ := setup(t)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { _, err := w.Run(ctx, false); done <- err }()
	time.Sleep(50 * time.Millisecond)
	if _, ok := Current(); !ok {
		t.Error("worker doesn't show as running")
	}
	if _, err := w.Run(ctx, true); !errors.Is(err, ErrBusy) {
		t.Errorf("second worker: %v", err)
	}
	w.Queue.Add(queue.Item{Kind: tmdb.Movie, TMDB: 1})
	for range 200 {
		if items, _ := w.Queue.Items(); len(items) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if items, _ := w.Queue.Items(); len(items) != 0 {
		t.Errorf("not picked up: %+v", items)
	}
	stop()
	if err := <-done; err != nil {
		t.Error(err)
	}
	if _, ok := Current(); ok {
		t.Error("still shows as running")
	}
}

func TestRepairKeepsOldFileOnFailure(t *testing.T) {
	w, c, _ := setup(t)
	good := filepath.Join(c.DownloadDir, "One (1960) [1].mp4")
	bad := filepath.Join(c.DownloadDir, "Two (1960) [2].mp4")
	os.WriteFile(good, video[:500], 0o644)
	os.WriteFile(bad, video[:500], 0o644)
	os.WriteFile(filepath.Join(c.DownloadDir, "[Group] holiday.mp4"), nil, 0o644)
	ds, err := job.Check(c.DownloadDir, "")
	if err != nil || len(ds) != 2 {
		t.Fatalf("%v %v", ds, err)
	}
	r, _ := w.Runner(nil)
	for _, d := range ds {
		err := r.Repair(context.Background(), d)
		if (err == nil) != (d.Path == good) {
			t.Errorf("%s: %v", d.Path, err)
		}
	}
	if b, _ := os.ReadFile(good); len(b) != len(video) {
		t.Error("not repaired")
	}
	if _, err := os.Stat(bad); err != nil {
		t.Error("deleted a file it couldn't replace")
	}
}

func TestHooksFromTheWorker(t *testing.T) {
	w, c, _ := setup(t)
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("IRIS_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	add := "echo $IRIS_EVENT >> " + log
	c.Hooks = map[string][]string{"finished": {add}, "failed": {add}, "queue-finished": {"sleep 0.1; " + add}}
	c.Save()
	w.Hooks = hook.New(nil)
	run := func() string {
		w.Run(context.Background(), true)
		w.Hooks.Wait()
		b, _ := os.ReadFile(log)
		os.Remove(log)
		return string(b)
	}
	w.Queue.Add(queue.Item{Kind: tmdb.Movie, TMDB: 1})
	if got := run(); got != "finished\nqueue-finished\n" {
		t.Errorf("%q", got)
	}
	// Film 4 fails but gets more tries
	w.Queue.Add(queue.Item{Kind: tmdb.Movie, TMDB: 4})
	if got := run(); got != "" {
		t.Errorf("%q", got)
	}
	p := filepath.Join(os.Getenv("XDG_STATE_HOME"), "iris", "queue.json")
	b, _ := os.ReadFile(p)
	s := strings.Replace(string(b), `"tries": 1`, `"tries": 4`, 1)
	i := strings.Index(s, `"retry_at": "`) + 13
	os.WriteFile(p, []byte(s[:i]+"2000"+s[i+4:]), 0o600)
	if got := run(); got != "failed\nqueue-finished\n" {
		t.Errorf("%q", got)
	}
	if items, _ := w.Queue.Items(); len(items) != 1 || items[0].State != queue.Failed {
		t.Errorf("%+v", items)
	}
}

func TestWorkerStopsWithoutTheQuality(t *testing.T) {
	w, _, files := setup(t)
	log := filepath.Join(t.TempDir(), "log")
	t.Setenv("IRIS_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	c := config.Default()
	c.Hooks = map[string][]string{"failed": {`echo "$IRIS_ERROR" >> ` + log}}
	c.Save()
	w.Hooks = hook.New(nil)
	w.Queue.Add(queue.Item{Kind: tmdb.Movie, TMDB: 1, Quality: "1080p"})
	w.Run(context.Background(), true)
	w.Hooks.Wait()
	items, _ := w.Queue.Items()
	want := "can't get 1080p: it doesn't exist, available: 720p"
	if len(items) != 1 || items[0].State != queue.Failed || !strings.Contains(items[0].Error, want) || !slices.Equal(items[0].Available, []string{"720p"}) {
		t.Errorf("%+v", items)
	}
	if b, _ := os.ReadFile(log); string(b) != want+"\n" {
		t.Errorf("%q", b)
	}
	if *files != 0 {
		t.Error("downloaded something else")
	}
}
