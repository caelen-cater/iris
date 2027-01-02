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
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
)

func clipOf(size int, fill byte) []byte {
	b := binary.BigEndian.AppendUint32([]byte("\x00\x00\x00\x10ftypisom\x00\x00\x00\x00\x00\x00\x00\x08moov"), uint32(size))
	return append(append(b, "mdat"...), bytes.Repeat([]byte{fill}, size-8)...)
}

// Serve a show where the only links are one torrent with both episodes in it
func pack(t *testing.T, clip func(int, byte) []byte) (r *Runner, one, two []byte, events func() []Event) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	one, two = clip(700_000, 1), clip(800_000, 2)
	seed := faketorrent.New(t, map[string][]byte{"Show.S01E01.mp4": one, "Show.S01E02.mp4": two, "notes.txt": []byte("hi")})
	nomdex := fakenomdex.Handler(fakenomdex.Show(1, "Show", fakenomdex.Episode(1, 1, "x", "1990-01-01"), fakenomdex.Episode(1, 2, "y", "1990-01-08")))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1") {
			nomdex(w, r)
			return
		}
		fmt.Fprintf(w, `{"streams":[{"name":"720p","infoHash":"%s","sources":["tracker:%s"]}]}`, seed.Hash, seed.Tracker)
	}))
	t.Cleanup(s.Close)
	c := config.Default()
	c.DownloadDir, c.Services, c.SearchKey = t.TempDir(), []config.Service{{URL: s.URL}}, fakenomdex.Key
	var got []Event
	r, err := New(c, func(e Event) { got = append(got, e) })
	if err != nil {
		t.Fatal(err)
	}
	r.Nomdex.Base, r.Get.Swarm, r.Get.Meet, r.Get.Again = s.URL+"/v1", faketorrent.Local, 20*time.Second, 200*time.Millisecond
	r.PendingGap, r.PendingFor = 20*time.Millisecond, 5*time.Second
	return r, one, two, func() []Event { return got }
}

func saved(t *testing.T, r *Runner, one, two []byte) {
	t.Helper()
	for i, want := range [][]byte{one, two} {
		m, _ := filepath.Glob(filepath.Join(r.Cfg.DownloadDir, "TV Shows", "*", "*", fmt.Sprintf("*S01E0%d*.mp4", i+1)))
		if len(m) != 1 {
			t.Fatalf("episode %d: %v", i+1, m)
		}
		if b, _ := os.ReadFile(m[0]); !bytes.Equal(b, want) {
			t.Errorf("episode %d is the wrong file", i+1)
		}
	}
}

func TestTorrentPack(t *testing.T) {
	r, one, two, events := pack(t, clipOf)
	if err := r.Run(t.Context(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), DryRun: true}); err != nil {
		t.Fatal(err)
	}
	es := slices.DeleteFunc(events(), func(e Event) bool { return e.Status != Planned })
	if len(es) != 2 || es[0].Total != int64(len(one)) || es[1].Total != int64(len(two)) || !strings.Contains(fmt.Sprint(es[1]), "S01E02") {
		t.Errorf("%+v", es)
	}
	if err := r.Run(t.Context(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1)}); err != nil {
		t.Fatal(err)
	}
	saved(t, r, one, two)
	if got := last(events(), Fetching); len(got) == 0 || got[0].From != "127.0.0.1, as a torrent" {
		t.Errorf("%+v", got)
	}
}

func TestTorrentKeepsToProxy(t *testing.T) {
	r, _, _, _ := pack(t, clipOf)
	c := r.Cfg
	c.Proxy = "127.0.0.1:9"
	through, err := New(c, nil)
	if err != nil || through.Get.Proxy == nil || through.Get.Proxy.Host != c.Proxy {
		t.Fatalf("%+v %v", through, err)
	}
}
