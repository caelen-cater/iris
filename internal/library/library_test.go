package library

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caelen-cater/iris/internal/tmdb"
)

func TestNames(t *testing.T) {
	film := tmdb.Media{Kind: tmdb.Movie, ID: 10, Title: "What: A Film?", Year: "1968"}
	if got := MoviePath("/lib", film); got != "/lib/Movies/What- A Film- (1968) [10]/What- A Film- (1968) [10]" {
		t.Error(got)
	}
	show := tmdb.Media{Kind: tmdb.TV, ID: 20, Title: "Some Show"}
	got := EpisodePath("/lib", show, tmdb.Episode{Season: 4, Number: 5, Name: "A/B"})
	if got != "/lib/TV Shows/Some Show [20]/Season 4/Some Show - S04E05 - A-B [20]" {
		t.Error(got)
	}
	long := tmdb.Media{ID: 20, Title: strings.Repeat("日本", 200)}
	got = EpisodePath("/lib", long, tmdb.Episode{Season: 1, Number: 1, Name: strings.Repeat("x", 400)})
	if n := len(filepath.Base(got)) + len(".mkv.part.json"); n > 255 {
		t.Errorf("name is %d bytes", n)
	}
	if got := clean(".."); got != "Untitled" {
		t.Error(got)
	}
}

func TestIndex(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{
		"Show A [1]/Season 1/Show A - S01E01 - Pilot [1].mkv",
		"Show C [tt3]/Season 1/Show C - S01E02 - Old [tt3].mkv",
		"[REC] (2007) [8].mp4",
		"[Group] holiday.mkv",
		"Show A [1]/Season 1/Show A - S01E02 - Two [1].part",
	} {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		os.WriteFile(filepath.Join(dir, p), nil, 0o644)
	}
	ix, err := Scan(dir)
	if err != nil || len(ix) != 3 {
		t.Fatalf("%v %v", ix, err)
	}
	a, b := tmdb.Media{Kind: tmdb.TV, ID: 1}, tmdb.Media{Kind: tmdb.TV, ID: 2}
	if _, ok := ix.Episode(a, 1, 1); !ok {
		t.Error("lost an episode")
	}
	if _, ok := ix.Episode(a, 1, 2); ok {
		t.Error("counted a partial download")
	}
	if _, ok := ix.Episode(b, 1, 1); ok {
		t.Error("counted another show's episode")
	}
	if _, ok := ix.Episode(tmdb.Media{Kind: tmdb.TV, ID: 3, IMDB: "tt3"}, 1, 2); !ok {
		t.Error("lost a v1 file with an IMDb ID")
	}
	if _, ok := ix.Movie(tmdb.Media{Kind: tmdb.Movie, ID: 8}); !ok {
		t.Error("brackets in the title broke the ID")
	}
}

func TestVerify(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg")
	}
	dir := t.TempDir()
	for _, ext := range []string{".mkv", ".mp4", ".avi", ".ts"} {
		p := filepath.Join(dir, "a"+ext)
		out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc=d=3:s=320x240", p).CombinedOutput()
		if err != nil {
			t.Fatalf("%s", out)
		}
		if got, err := Verify(p); err != nil || got != ext {
			t.Errorf("good %s: %s %v", ext, got, err)
		}
		if ext == ".ts" {
			continue // No length stored in ts files
		}
		b, _ := os.ReadFile(p)
		os.WriteFile(p, b[:len(b)*2/3], 0o644)
		if _, err := Verify(p); !errors.Is(err, ErrTruncated) {
			t.Errorf("cut %s: %v", ext, err)
		}
	}
	p := filepath.Join(dir, "page.mkv")
	os.WriteFile(p, []byte(strings.Repeat("<html>", 500)), 0o644)
	if _, err := Verify(p); !errors.Is(err, ErrNotVideo) {
		t.Errorf("web page: %v", err)
	}
	os.WriteFile(p, nil, 0o644)
	if _, err := Verify(p); err == nil {
		t.Error("empty file passed")
	}
}

func TestDuration(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("needs ffmpeg")
	}
	for _, ext := range []string{".mkv", ".mp4"} {
		p := filepath.Join(t.TempDir(), "a"+ext)
		if out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=d=30:s=64x64:r=5", p).CombinedOutput(); err != nil {
			t.Fatalf("%s", out)
		}
		if d := Duration(p).Seconds(); d < 29.5 || d > 30.5 {
			t.Errorf("%s is %v seconds", ext, d)
		}
	}
}

func TestFolder(t *testing.T) {
	show := tmdb.Media{Kind: tmdb.TV, ID: 1}
	for in, want := range map[string]string{
		"/lib/Show [1]/Season 2/Show - S02E01 - x [1].mkv":            "/lib/Show [1]",
		"/lib/Kids/TV/My Show/Season 2/Show - S02E01 - x [1].mkv":     "/lib/Kids/TV/My Show",
		"TV Shows/Show [1]/Season 2/Show - S02E01 - x [1].mkv":        "TV Shows/Show [1]",
		"/lib/Show - S02E01 - x [1].mkv":                              "",
		"Season 2/Show - S02E01 - x [1].mkv":                          "",
		"/lib/TV Shows/Other [2]/Season 2/Other - S02E01 - x [2].mkv": "",
	} {
		e, _ := ParseName(in)
		if got := (Index{e}).Folder(show); got != want {
			t.Errorf("%s is in %q", in, got)
		}
	}
}
