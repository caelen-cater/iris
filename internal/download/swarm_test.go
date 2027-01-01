package download

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/download/faketorrent"
	"github.com/caelen-cater/iris/internal/library"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/throttle"
	"github.com/caelen-cater/iris/internal/torrent"
)

func movie(size int) []byte {
	b := binary.BigEndian.AppendUint32([]byte("\x00\x00\x00\x10ftypisom\x00\x00\x00\x00\x00\x00\x00\x08moov"), uint32(size))
	b = append(b, "mdat"...)
	noise := make([]byte, size-8)
	rand.NewChaCha8([32]byte{9}).Read(noise)
	return append(b, noise...)
}

func swarmed(t *testing.T) (Getter, string) {
	g := New(nil)
	g.Limit, g.Meet, g.Quiet, g.Again, g.Swarm = throttle.New(), 20*time.Second, 20*time.Second, 200*time.Millisecond, faketorrent.Local
	return g, filepath.Join(t.TempDir(), "Film")
}

func TestTorrent(t *testing.T) {
	t.Chdir(t.TempDir())
	const size = 9<<20 + 12345
	video := movie(size)
	s := faketorrent.New(t, map[string][]byte{"a.txt": movie(300_000), "film.m4v": video, "z.txt": movie(300_000)})
	ask := torrent.Torrent{Hash: s.Hash, Trackers: []string{s.Tracker}, Index: -1}
	g, base := swarmed(t)
	if in, err := g.Look(t.Context(), ask); err != nil || in.Size != int64(len(video)) || in.Ext != ".mp4" {
		t.Errorf("%+v %v", in, err)
	}

	// Stop part way through
	ctx, stop := context.WithCancel(t.Context())
	var from, last int64 = -1, 0
	o := Options{For: "x", Stream: "s", Progress: func(file string, done, total int64) {
		if from < 0 {
			from = done
		}
		if got, err := os.ReadFile(file); err != nil || int64(len(got)) < done || !bytes.Equal(got[:done], video[:done]) || total != int64(len(video)) {
			t.Fatalf("not in order at %d: %v", done, err)
		}
		if last = done; done > size/2 {
			stop()
		}
	}}
	if _, err := g.Torrent(ctx, ask, base, o); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if Unfinished(base, "x") != "s" || Unfinished(base, "y") != "" {
		t.Error("can't find it to resume")
	}
	if _, ok := Finished(base, "x"); ok {
		t.Error("half a file looks finished")
	}
	// A direct link can't carry on from this
	if n, _ := resumable(base, "x"); n != 0 {
		t.Error("a direct link would resume it")
	}

	stopped := last
	from, stop = -1, func() {}
	file, err := g.Torrent(t.Context(), ask, base, o)
	if err != nil {
		t.Fatal(err)
	}
	if from == 0 || from > stopped || from < size/3 {
		t.Errorf("stopped at %d but carried on from %d", stopped, from)
	}
	if got, _ := os.ReadFile(file); !bytes.Equal(got, video) || filepath.Ext(file) != ".mp4" {
		t.Errorf("%s is different, %d bytes", file, len(got))
	}
	if f, ok := Finished(base, "x"); !ok || f != file {
		t.Error("doesn't look finished")
	}
	if left, _ := os.ReadDir(filepath.Dir(base)); len(left) != 2 {
		t.Errorf("left behind %v", left)
	}
	for _, a := range s.Agents() {
		if a != netx.UserAgent() && a != "" {
			t.Errorf("called itself %q", a)
		}
	}
	if left, _ := os.ReadDir("."); len(left) > 0 {
		t.Errorf("left %v in the folder it ran from", left)
	}
}

func TestTorrentProblems(t *testing.T) {
	bad := movie(600_000)
	copy(bad, "not a video")
	s := faketorrent.New(t, map[string][]byte{"film.mkv": bad, "Show.S01E01.mkv": bad})
	ask := torrent.Torrent{Hash: s.Hash, Trackers: []string{s.Tracker}, Index: -1, File: "film.mkv"}
	g, base := swarmed(t)
	if _, err := g.Torrent(t.Context(), ask, base, Options{}); !errors.Is(err, library.ErrNotVideo) {
		t.Errorf("not a video: %v", err)
	}
	if _, err := g.Torrent(t.Context(), torrent.Torrent{Hash: s.Hash, Trackers: ask.Trackers, Index: -1, Season: 1, Episode: 2}, base, Options{}); err == nil {
		t.Error("picked the wrong file")
	}
	if left, _ := os.ReadDir(filepath.Dir(base)); len(left) != 0 {
		t.Errorf("left behind %v", left)
	}
	var disk *fs.PathError
	if _, err := g.Torrent(t.Context(), ask, filepath.Join(base, "gone", "x"), Options{}); !errors.As(err, &disk) {
		t.Errorf("no folder: %v", err)
	}

	g.Meet, g.Quiet = 500*time.Millisecond, 500*time.Millisecond
	ask.Hash = "11ea02584fa6351956f35671962ab46354d99060"
	if _, err := g.Torrent(t.Context(), ask, base, Options{}); err != ErrNobody {
		t.Errorf("nobody sharing it: %v", err)
	}
}

// One person sharing it, who hangs up on the first few tries
func TestTorrentTriesAgain(t *testing.T) {
	video := movie(600_000)
	s := faketorrent.New(t, map[string][]byte{"film.mp4": video})
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	s.Claim = l.Addr().String()
	var tries atomic.Int32
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", s.Addr())
			if tries.Add(1) < 4 || err != nil {
				c.Close()
				continue
			}
			go func() { io.Copy(out, c); out.Close() }()
			go func() { io.Copy(c, out); c.Close() }()
		}
	}()
	g, base := swarmed(t)
	file, err := g.Torrent(t.Context(), torrent.Torrent{Hash: s.Hash, Trackers: []string{s.Tracker}, Index: -1}, base, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(file); !bytes.Equal(got, video) || tries.Load() < 4 {
		t.Errorf("%d bytes after %d tries", len(got), tries.Load())
	}
}

func TestTorrentGoesQuiet(t *testing.T) {
	video := movie(12 << 20)
	s := faketorrent.New(t, map[string][]byte{"film.mp4": video})
	g, base := swarmed(t)
	g.Quiet = 2 * time.Second
	// Slow enough to stop the other side before it's done
	g.Limit.Set("6MB/s", "")
	_, err := g.Torrent(t.Context(), torrent.Torrent{Hash: s.Hash, Trackers: []string{s.Tracker}, Index: 0}, base, Options{Progress: func(_ string, done, _ int64) {
		if done > 2<<20 {
			s.Stop()
		}
	}})
	if m, ok := read(base); err != ErrStalled || !ok || m.Have == 0 {
		t.Errorf("%v, kept %+v", err, m)
	}
}
