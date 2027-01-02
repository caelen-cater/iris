package remote

import (
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/remote/fakes3"
)

func file(t *testing.T, size int) (string, []byte) {
	b := make([]byte, size)
	rand.NewChaCha8([32]byte{}).Read(b)
	p := filepath.Join(t.TempDir(), "x.mkv")
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return p, b
}

func TestS3(t *testing.T) {
	s, c := fakes3.New(t)
	b, err := Open(c, "")
	if err != nil {
		t.Fatal(err)
	}
	if ix, err := b.Scan(t.Context()); err != nil || len(ix) != 0 {
		t.Errorf("empty bucket: %v %v", ix, err)
	}
	const one, two = "Show A [1]/Season 1/Show A - S01E01 - It's & <Pilot> [1].mkv", "Show A [1]/Season 1/Show A - S01E02 - Two [1].mkv"
	// Left over from an upload that was cut off
	s.Uploads["media/"+two+"#9"] = map[int][]byte{1: {1}}
	for rel, size := range map[string]int{one: 300_000, two: 2*partSize + 5} {
		local, want := file(t, size)
		var last int64
		if err := b.Put(t.Context(), local, rel, func(d, _ int64) { last = d }); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(s.Files["media/"+rel], want) || last != int64(size) {
			t.Errorf("%s arrived as %d bytes, progress %d", rel, len(s.Files["media/"+rel]), last)
		}
	}
	s.Files["other/Show A - S01E03 - Three [1].mkv"] = []byte("x")
	ix, err := b.Scan(t.Context())
	if _, ok := ix.Episode(nomdex.Media{Kind: nomdex.TV, TMDB: 1}, 1, 2); err != nil || !ok || len(ix) != 2 || ix[0].Path != one {
		t.Errorf("scan: %v %v", ix, err)
	}
	if err := b.Test(t.Context()); err != nil || len(s.Files) != 3 || len(s.Uploads) != 0 {
		t.Errorf("test: %v, left %d files and %d uploads", err, len(s.Files), len(s.Uploads))
	}
	if len(s.Agents) != 1 || !s.Agents[netx.UserAgent()] {
		t.Errorf("called itself %v", s.Agents)
	}
}

func TestS3Stopped(t *testing.T) {
	s, c := fakes3.New(t)
	b, err := Open(c, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	s.Part = stop
	local, _ := file(t, partSize+5)
	if err := b.Put(ctx, local, "a.mkv", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("gave %v", err)
	}
	s.Look(func() {
		if len(s.Files) != 0 || len(s.Uploads) != 0 {
			t.Errorf("left %d files and %d uploads", len(s.Files), len(s.Uploads))
		}
	})
}

func TestS3Problems(t *testing.T) {
	_, good := fakes3.New(t)
	for want, change := range map[string]func(*config.Mirror){
		"no bucket called nope":   func(c *config.Mirror) { c.Bucket = "nope" },
		"access key was rejected": func(c *config.Mirror) { c.AccessKey = "WRONG" },
		"needs an access_key":     func(c *config.Mirror) { c.SecretKey = "" },
		"connection refused":      func(c *config.Mirror) { c.Endpoint = "http://127.0.0.1:1" },
		"leave the bucket off":    func(c *config.Mirror) { c.Endpoint += "/films" },
	} {
		c := good
		change(&c)
		b, err := Quick(c, "")
		if err == nil {
			err = b.Test(t.Context())
		}
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "FAKE") {
			t.Errorf("wanted %q, got %v", want, err)
		}
	}
}

func TestRegion(t *testing.T) {
	for host, want := range map[string]string{
		"s3.us-west-004.backblazeb2.com":  "us-west-004",
		"s3.eu-central-1.wasabisys.com":   "eu-central-1",
		"abc.r2.cloudflarestorage.com":    "auto",
		"abc.eu.r2.cloudflarestorage.com": "auto",
		aws:                               "",
		"nas:9000":                        "",
	} {
		if got := region("", host); got != want {
			t.Errorf("%s gave %q", host, got)
		}
		if region("mine", host) != "mine" {
			t.Errorf("%s ignored the setting", host)
		}
	}
}
