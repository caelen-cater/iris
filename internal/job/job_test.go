package job

import (
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
)

type record struct {
	mu        sync.Mutex
	order     []string
	now, most int
}

func (r *record) take() ([]string, int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	o := r.order
	r.order = nil
	return o, r.most
}

// Serve a six episode show and record what overlaps
func show(t *testing.T, parallel int) (*Runner, *record) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	body := append([]byte("\x00\x00\x00\x10ftypisom\x00\x00\x00\x00\x00\x00\x00\x08moov"), binary.BigEndian.AppendUint32(nil, 108)...)
	body = append(append(body, "mdat"...), make([]byte, 100)...)
	rec := &record{}
	var eps []fakenomdex.Entry
	for i := range 6 {
		eps = append(eps, fakenomdex.Episode(1, i+1, "x", "1990-01-01"))
	}
	nomdex := fakenomdex.Handler(fakenomdex.Show(1, "Show", eps...))
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case strings.HasPrefix(p, "/v1"):
			nomdex(w, r)
		case strings.HasPrefix(p, "/file/"):
			rec.mu.Lock()
			rec.order = append(rec.order, fmt.Sprintf("%s+%d", p[6:], rec.now))
			rec.now++
			rec.most = max(rec.most, rec.now)
			rec.mu.Unlock()
			time.Sleep(40 * time.Millisecond)
			rec.mu.Lock()
			rec.now--
			rec.mu.Unlock()
			w.Header().Set("Content-Type", "video/mp4")
			w.Write(body)
		default:
			ep := strings.TrimSuffix(p[strings.LastIndex(p, ":")+1:], ".json")
			w.Write([]byte(`{"streams":[{"name":"720p","url":"` + s.URL + `/file/` + ep + `"}]}`))
		}
	}))
	t.Cleanup(s.Close)
	c := config.Default()
	c.DownloadDir, c.Services, c.SearchKey, c.Parallel = t.TempDir(), []config.Service{{URL: s.URL}}, fakenomdex.Key, parallel
	r, err := New(c, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Nomdex.Base = s.URL + "/v1"
	return r, rec
}

func TestFirstEpisodeFinishesFirst(t *testing.T) {
	r, rec := show(t, 3)
	if err := r.Run(context.Background(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), Episodes: "2-6"}); err != nil {
		t.Fatal(err)
	}
	o, most := rec.take()
	if len(o) != 5 || o[0] != "2+0" || o[1][2:] != "0" || most != 3 {
		t.Errorf("order %v, %d at once", o, most)
	}
	// Fetch only episode 1
	err := r.Run(context.Background(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1)})
	if o, _ := rec.take(); err != nil || len(o) != 1 {
		t.Errorf("%v %v", o, err)
	}
}

func TestNoPriority(t *testing.T) {
	r, rec := show(t, 4)
	if err := r.Run(context.Background(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), Priority: new(int)}); err != nil {
		t.Fatal(err)
	}
	if o, most := rec.take(); len(o) != 6 || most != 4 {
		t.Errorf("order %v, %d at once", o, most)
	}
}

func TestStopping(t *testing.T) {
	r, rec := show(t, 2)
	ctx, stop := context.WithCancel(context.Background())
	time.AfterFunc(60*time.Millisecond, stop)
	if err := r.Run(ctx, Request{Kind: nomdex.TV, ID: fakenomdex.ID(1)}); err != context.Canceled {
		t.Error(err)
	}
	if o, _ := rec.take(); len(o) > 3 {
		t.Errorf("kept going: %v", o)
	}
}

func TestPriorityCount(t *testing.T) {
	r, rec := show(t, 4)
	n := 3
	if err := r.Run(context.Background(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), Priority: &n}); err != nil {
		t.Fatal(err)
	}
	o, most := rec.take()
	if len(o) != 6 || !slices.Equal(o[:3], []string{"1+0", "2+0", "3+0"}) || o[3][2:] != "0" || most != 3 {
		t.Errorf("order %v, %d at once", o, most)
	}
}

func TestProfileChangesTheRun(t *testing.T) {
	r, _ := show(t, 4)
	other := t.TempDir()
	r.Cfg.Profiles = map[string]map[string]any{"laptop": {"download_dir": filepath.Join(other, "l"), "priority": int64(0)}}
	if err := r.Run(context.Background(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), Episodes: "1", Seasons: "1", Profile: "laptop"}); err != nil {
		t.Fatal(err)
	}
	if ps, _ := filepath.Glob(filepath.Join(other, "l", "TV Shows", "*", "*", "*.mp4")); len(ps) != 1 {
		t.Error("ignored the profile's folder")
	}
	if err := r.Run(context.Background(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), Profile: "gone"}); err == nil || !strings.Contains(err.Error(), "laptop") {
		t.Error(err)
	}
}

func TestSettingsForOne(t *testing.T) {
	r, rec := show(t, 4)
	other := t.TempDir()
	r.Cfg.Profiles = map[string]map[string]any{"laptop": {"download_dir": filepath.Join(other, "l"), "quality": "4k"}}
	if err := r.Run(context.Background(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), Seasons: "1", Episodes: "1", Profile: "laptop",
		Settings: map[string]string{"download_dir": filepath.Join(other, "mine"), "quality": "720p"}}); err != nil {
		t.Fatal(err)
	}
	if ps, _ := filepath.Glob(filepath.Join(other, "mine", "TV Shows", "*", "*", "*.mp4")); len(ps) != 1 {
		t.Error("ignored the folder for this download")
	}
	rec.take()
	for _, bad := range []map[string]string{{"quality": "big"}, {"tmdb_token": "x"}, {"what": "x"}} {
		if err := r.Run(context.Background(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), Settings: bad}); err == nil {
			t.Errorf("%v was fine", bad)
		}
	}
	if o, _ := rec.take(); len(o) != 0 || r.Cfg.Quality != "best" {
		t.Error("downloaded with bad settings, or changed them for good")
	}
}
