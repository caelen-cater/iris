package job

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
)

// Make a video with Japanese audio on and English off
func dubbed(size int, fill byte) []byte {
	atom := func(kind string, data ...[]byte) []byte {
		b := slices.Concat(data...)
		return append(append(binary.BigEndian.AppendUint32(nil, uint32(len(b)+8)), kind...), b...)
	}
	trak := func(code uint16, on byte) []byte {
		return atom("trak", atom("tkhd", []byte{0, 0, 0, on}, make([]byte, 80)), atom("mdia",
			atom("mdhd", make([]byte, 20), binary.BigEndian.AppendUint16(nil, code), []byte{0, 0}),
			atom("hdlr", make([]byte, 8), []byte("soun"), make([]byte, 13))))
	}
	jpn, eng := uint16('j'-96)<<10|('p'-96)<<5|('n'-96), uint16('e'-96)<<10|('n'-96)<<5|('g'-96)
	return slices.Concat(atom("ftyp", []byte("isom\x00\x00\x00\x00")), atom("moov", trak(jpn, 1), trak(eng, 0)), atom("mdat", bytes.Repeat([]byte{fill}, size)))
}

// Say which tracks are on, like 10 for only the first
func playing(b []byte) (out string) {
	for range 2 {
		_, rest, _ := bytes.Cut(b, []byte("tkhd"))
		if len(rest) < 4 {
			return out
		}
		out, b = out+fmt.Sprint(rest[3]), rest
	}
	return out
}

func TestRightLanguageByDefault(t *testing.T) {
	body := dubbed(40<<20, 7)
	seen := make(chan string, 1)
	tries := 0
	r, _ := watched(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"x"`)
		w.Header().Set("Content-Type", "video/mp4")
		if tries++; tries > 1 {
			// Carries on with a file it has already changed
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		w.Write(body[:4<<20])
		w.(http.Flusher).Flush()
		select {
		case <-seen:
		case <-time.After(10 * time.Second):
			t.Error("never changed it while downloading")
		}
		panic(http.ErrAbortHandler)
	})
	r.On = func(e Event) {
		if b, _ := os.ReadFile(e.File); e.Status == Fetching && playing(b) == "01" {
			select {
			case seen <- "":
			default:
			}
		}
	}
	r.Hooks = nil
	err := r.Run(context.Background(), Request{Kind: nomdex.Movie, ID: fakenomdex.ID(1), Settings: map[string]string{"audio_languages": "english"}})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := filepath.Glob(filepath.Join(r.Cfg.DownloadDir, "*", "*", "*.mp4"))
	if len(m) != 1 || tries != 2 {
		t.Fatal(m, tries)
	}
	got, _ := os.ReadFile(m[0])
	if playing(got) != "01" || len(got) != len(body) || !bytes.Equal(got[1000:], body[1000:]) {
		t.Errorf("%s, %d bytes instead of %d", playing(got), len(got), len(body))
	}
}

// Anything changed before the end would get sent to others
func TestTorrentLanguageAfter(t *testing.T) {
	r, _, _, _ := pack(t, dubbed)
	on := r.On
	r.On = func(e Event) {
		if b, _ := os.ReadFile(e.File); e.Status == Fetching && playing(b) == "01" {
			t.Error("changed it while sharing it")
		}
		on(e)
	}
	r.Cfg.Audio = "en"
	if err := r.Run(t.Context(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1)}); err != nil {
		t.Fatal(err)
	}
	m, _ := filepath.Glob(filepath.Join(r.Cfg.DownloadDir, "TV Shows", "*", "*", "*.mp4"))
	if len(m) != 2 {
		t.Fatal(m)
	}
	for _, p := range m {
		if b, _ := os.ReadFile(p); playing(b) != "01" {
			t.Errorf("%s in %s", playing(b), p)
		}
	}
}
