package job

import (
	"bytes"
	"encoding/binary"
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
	"github.com/caelen-cater/iris/internal/download/faketorrent"
	"github.com/caelen-cater/iris/internal/tmdb"
)

func clipOf(size int, fill byte) []byte {
	b := binary.BigEndian.AppendUint32([]byte("\x00\x00\x00\x10ftypisom\x00\x00\x00\x00\x00\x00\x00\x08moov"), uint32(size))
	return append(append(b, "mdat"...), bytes.Repeat([]byte{fill}, size-8)...)
}

// Serve a show where the only links are one torrent with both episodes in it
func pack(t *testing.T) (r *Runner, one, two []byte, events func() []Event) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	one, two = clipOf(700_000, 1), clipOf(800_000, 2)
	seed := faketorrent.New(t, map[string][]byte{"Show.S01E01.mp4": one, "Show.S01E02.mp4": two, "notes.txt": []byte("hi")})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/3/tv/1":
			w.Write([]byte(`{"name":"Show","seasons":[{"season_number":1}],"external_ids":{"imdb_id":"tt1"}}`))
		case "/3/tv/1/season/1":
			w.Write([]byte(`{"episodes":[{"episode_number":1,"name":"x"},{"episode_number":2,"name":"y"}]}`))
		default:
			fmt.Fprintf(w, `{"streams":[{"name":"720p","infoHash":"%s","sources":["tracker:%s"]}]}`, seed.Hash, seed.Tracker)
		}
	}))
	t.Cleanup(s.Close)
	c := config.Default()
	c.DownloadDir, c.Services, c.SearchKey = t.TempDir(), []string{s.URL}, "t"
	var got []Event
	r, err := New(c, func(e Event) { got = append(got, e) })
	if err != nil {
		t.Fatal(err)
	}
	r.TMDB.Base, r.Get.Swarm, r.Get.Meet = s.URL+"/3", faketorrent.Local, 20*time.Second
	r.PendingGap, r.PendingFor = 20*time.Millisecond, 5*time.Second
	return r, one, two, func() []Event { return got }
}

func saved(t *testing.T, r *Runner, one, two []byte) {
	t.Helper()
	for i, want := range [][]byte{one, two} {
		m, _ := filepath.Glob(filepath.Join(r.Cfg.DownloadDir, "*", "*", fmt.Sprintf("*S01E0%d*.mp4", i+1)))
		if len(m) != 1 {
			t.Fatalf("episode %d: %v", i+1, m)
		}
		if b, _ := os.ReadFile(m[0]); !bytes.Equal(b, want) {
			t.Errorf("episode %d is the wrong file", i+1)
		}
	}
}

func TestTorrentPack(t *testing.T) {
	r, one, two, events := pack(t)
	if err := r.Run(t.Context(), Request{Kind: tmdb.TV, ID: 1, DryRun: true}); err != nil {
		t.Fatal(err)
	}
	es := slices.DeleteFunc(events(), func(e Event) bool { return e.Status != Planned })
	if len(es) != 2 || es[0].Total != int64(len(one)) || es[1].Total != int64(len(two)) || !strings.Contains(fmt.Sprint(es[1]), "S01E02") {
		t.Errorf("%+v", es)
	}
	if err := r.Run(t.Context(), Request{Kind: tmdb.TV, ID: 1}); err != nil {
		t.Fatal(err)
	}
	saved(t, r, one, two)
}

func TestTorrentNeedsNoProxy(t *testing.T) {
	r, _, _, _ := pack(t)
	r.Cfg.Proxy = "127.0.0.1:9"
	for _, dry := range []bool{true, false} {
		err := r.Run(t.Context(), Request{Kind: tmdb.TV, ID: 1, DryRun: dry})
		if err == nil || !strings.Contains(err.Error(), "can't go through your proxy") || !Final(err) {
			t.Error(err)
		}
	}
}
