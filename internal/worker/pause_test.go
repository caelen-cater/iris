package worker

import (
	"context"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/job"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
	"github.com/caelen-cater/iris/internal/queue"
)

// Send a big enough film slowly, until told to hurry up
func slow(t *testing.T) (w Worker, dir string, fast chan struct{}, log func() string) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("IRIS_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	const size = 40 << 20
	body := make([]byte, size)
	copy(body, video[:24])
	binary.BigEndian.PutUint32(body[24:], size-24)
	copy(body[28:], "mdat")
	fast = make(chan struct{})
	nomdex := fakenomdex.Handler(fakenomdex.Film(1, "Film 1", "1960-01-01"), fakenomdex.Film(2, "Film 2", "1960-01-01"))
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasPrefix(p, "/v1"):
			nomdex(rw, r)
		case p == "/file":
			from := 0
			if h := r.Header.Get("Range"); h != "" {
				for _, c := range strings.TrimSuffix(strings.TrimPrefix(h, "bytes="), "-") {
					from = from*10 + int(c-'0')
				}
				rw.Header().Set("Content-Range", "bytes "+strings.TrimSuffix(strings.TrimPrefix(h, "bytes="), "-")+"-41943039/41943040")
			}
			rw.Header().Set("ETag", `"x"`)
			rw.Header().Set("Content-Type", "video/mp4")
			if from > 0 {
				rw.WriteHeader(http.StatusPartialContent)
			} else {
				rw.Header().Set("Content-Length", "41943040")
			}
			for from < size && r.Context().Err() == nil {
				n := min(from+64<<10, size)
				rw.Write(body[from:n])
				rw.(http.Flusher).Flush()
				from = n
				select {
				case <-fast:
				case <-time.After(10 * time.Millisecond):
				case <-r.Context().Done():
				}
			}
		default:
			rw.Write([]byte(`{"streams":[{"name":"1080p","url":"` + s.URL + `/file"}]}`))
		}
	}))
	t.Cleanup(s.Close)
	path := filepath.Join(t.TempDir(), "log")
	c := config.Default()
	c.DownloadDir, c.Services, c.SearchKey = filepath.Join(t.TempDir(), "lib"), []config.Service{{URL: s.URL}}, fakenomdex.Key
	add := `echo "$IRIS_EVENT $IRIS_TITLE $IRIS_YEAR $IRIS_QUALITY $IRIS_SIZE" >> ` + path
	c.Hooks = map[string][]string{"paused": {add}, "resumed": {add}, "started": {add}, "finished": {add}, "queue-finished": {add}}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	q, err := queue.Open()
	if err != nil {
		t.Fatal(err)
	}
	h := hook.New(func(s string) { t.Error(s) })
	w = Worker{Queue: q, Parallel: 2, Poll: 10 * time.Millisecond, Hooks: h, Runner: func(on func(job.Event)) (*job.Runner, error) {
		r, err := job.New(c, on)
		if err == nil {
			r.Nomdex.Base = s.URL + "/v1"
		}
		return r, err
	}}
	return w, c.DownloadDir, fast, func() string {
		h.Wait()
		b, _ := os.ReadFile(path)
		return string(b)
	}
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 1500 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("never happened: " + what)
}

func TestPauseAndResume(t *testing.T) {
	w, dir, fast, log := slow(t)
	a, _ := w.Queue.Add(queue.Item{Kind: nomdex.Movie, Media: fakenomdex.ID(1), Title: "Film 1 (1960)"})
	b, _ := w.Queue.Add(queue.Item{Kind: nomdex.Movie, Media: fakenomdex.ID(2), Title: "Film 2 (1960)"})
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx, false); close(done) }()
	defer func() { stop(); <-done }()
	running := func() (n int) {
		s, _ := Current()
		for _, a := range s.Active {
			if a.Done > 0 {
				n++
			}
		}
		return n
	}
	state := func(id int) queue.State {
		items, _ := w.Queue.Items()
		for _, it := range items {
			if it.ID == id {
				return it.State
			}
		}
		return ""
	}
	until(t, "both downloading", func() bool { return running() == 2 })
	if _, changed, err := Pause(w.Queue, w.Hooks, a.ID, true); !changed || err != nil {
		t.Fatal(changed, err)
	}
	until(t, "first stops", func() bool { return state(a.ID) == queue.Waiting && running() == 1 })
	part, _ := filepath.Glob(filepath.Join(filepath.Dir(dir), "*", "Film 1*.mp4"))
	if len(part) != 1 {
		t.Fatalf("partial file is gone: %v", part)
	}
	before, _ := os.Stat(part[0])
	time.Sleep(50 * time.Millisecond)
	if after, _ := os.Stat(part[0]); after.Size() != before.Size() || state(b.ID) != queue.Running {
		t.Error("the wrong one was paused")
	}
	// Now everything, then remove the second one
	if changed, err := PauseAll(w.Queue, w.Hooks, true); !changed || err != nil {
		t.Fatal(changed, err)
	}
	until(t, "all stop", func() bool { return running() == 0 })
	if err := w.Queue.Remove(b.ID); err != nil {
		t.Error(err)
	}
	PauseAll(w.Queue, w.Hooks, false)
	time.Sleep(50 * time.Millisecond)
	if running() != 0 {
		t.Error("resuming the queue started a film paused by itself")
	}
	close(fast)
	Pause(w.Queue, w.Hooks, a.ID, false)
	until(t, "finishes", func() bool { return state(a.ID) == "" })
	if st, err := os.Stat(filepath.Join(dir, "Movies", "Film 1 (1960) [fake0001]", "Film 1 (1960) [fake0001].mp4")); err != nil || st.Size() != 40<<20 {
		t.Error("not in the library", err)
	}
	var got []string
	until(t, "last hook", func() bool { got = strings.Split(log(), "\n"); return strings.Contains(log(), "queue-finished") })
	count := map[string]int{}
	for _, l := range got {
		count[strings.Join(strings.Fields(l), " ")]++
	}
	for l, n := range map[string]int{
		"started Film 1 1960 1080p 41943040": 1, "started Film 2 1960 1080p 41943040": 1, "paused Film 1 1960 1080p 41943040": 1,
		"paused": 1, "resumed": 1, "resumed Film 1 1960": 1, "finished Film 1 1960 1080p 41943040": 1, "queue-finished": 1,
	} {
		if count[l] != n {
			t.Errorf("%d of %q in %q", count[l], l, got)
		}
	}
	if len(got) != 9 {
		t.Errorf("%q", got)
	}
}

func TestRepairWaitsForTheWholeFile(t *testing.T) {
	w, dir, fast, _ := slow(t)
	os.MkdirAll(dir, 0o755)
	bad := filepath.Join(dir, "Film 1 (1960) [1].mkv")
	os.WriteFile(bad, video[:500], 0o644)
	os.WriteFile(filepath.Join(dir, "Film 2 (1960) [2].mp4"), video[:500], 0o644)
	ds, err := job.Check(dir, "film 1")
	if err != nil || len(ds) != 1 || ds[0].Path != bad {
		t.Fatalf("%+v %v", ds, err)
	}
	started := make(chan struct{}, 1000)
	r, _ := w.Runner(func(e job.Event) {
		if e.Done > 1<<20 {
			select {
			case started <- struct{}{}:
			default:
			}
		}
	})
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- r.Repair(ctx, ds[0]) }()
	<-started
	if b, _ := os.ReadFile(bad); len(b) != 500 {
		t.Error("touched it before the new one was ready")
	}
	stop()
	if err := <-done; err != context.Canceled {
		t.Error(err)
	}
	if b, _ := os.ReadFile(bad); len(b) != 500 {
		t.Error("touched it after being stopped")
	}
	close(fast)
	if err := r.Repair(context.Background(), ds[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Error("old one is still there")
	}
	if st, err := os.Stat(filepath.Join(dir, "Film 1 (1960) [1].mp4")); err != nil || st.Size() != 40<<20 {
		t.Error(err)
	}
}
