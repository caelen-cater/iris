package torrent

import (
	"errors"
	"strings"
	"testing"
)

const hash = "11ea02584fa6351956f35671962ab46354d99060"

func TestHash(t *testing.T) {
	for in, want := range map[string]string{
		hash: hash, strings.ToUpper(hash): hash, "CHVAEWCPUY2RSVXTKZYZMKVUMNKNTEDA": hash,
		"": "", "abc": "", strings.Repeat("z", 40): "", strings.Repeat("1", 32): "",
	} {
		if got := Hash(in); got != want {
			t.Errorf("%q gave %q", in, got)
		}
	}
}

func TestMagnet(t *testing.T) {
	in := Torrent{Hash: hash, Trackers: []string{"udp://a.example:80/announce", "https://b.example/x?k=1&y=2"}, Index: -1}
	got, ok := Magnet(in.Magnet())
	if !ok || got.Hash != hash || len(got.Trackers) != 2 || got.Trackers[1] != in.Trackers[1] || got.Index != -1 {
		t.Errorf("%+v", got)
	}
	for _, bad := range []string{"", "http://a/b", "magnet:?dn=x", "magnet:?xt=urn:btih:abc"} {
		if _, ok := Magnet(bad); ok {
			t.Errorf("read %q", bad)
		}
	}
}

func TestPick(t *testing.T) {
	film := []File{{"Film/sample.mkv", 5}, {"Film/film.mkv", 900}, {"Film/extras.zip", 5000}, {"Film/x.srt", 1}}
	pack := []File{{"Show/Show.S01E01.mkv", 9}, {"Show/Show.S01E02.mkv", 8}, {"Show/show 1x03.mp4", 8}, {"Show/Show.S01E02.sample.mkv", 1}, {"Show/extra.mkv", 20}}
	for _, c := range []struct {
		name  string
		t     Torrent
		files []File
		want  int
		err   error
	}{
		{"biggest video", Torrent{Index: -1}, film, 1, nil},
		{"what the add-on says", Torrent{Index: 0}, film, 0, nil},
		{"index isn't a video", Torrent{Index: 2}, film, 1, nil},
		{"index doesn't exist", Torrent{Index: 40}, film, 1, nil},
		{"name beats index", Torrent{Index: 0, File: "film.mkv"}, film, 1, nil},
		{"episode", Torrent{Index: -1, Season: 1, Episode: 2}, pack, 1, nil},
		{"other numbering", Torrent{Index: -1, Season: 1, Episode: 3}, pack, 2, nil},
		{"index is another episode", Torrent{Index: 0, Season: 1, Episode: 2}, pack, 1, nil},
		{"index is right", Torrent{Index: 3, Season: 1, Episode: 2}, pack, 3, nil},
		{"unnumbered index", Torrent{Index: 4, Season: 0, Episode: 1}, pack, 4, nil},
		{"only one", Torrent{Index: -1, Season: 2, Episode: 1}, []File{{"ep.mkv", 1}, {"a.txt", 1}}, 0, nil},
		{"missing", Torrent{Index: -1, Season: 1, Episode: 9}, pack[:3], 0, ErrNoEpisode},
		{"nothing", Torrent{Index: -1}, film[2:], 0, ErrNoVideo},
	} {
		got, err := c.t.Pick(c.files)
		if got != c.want || !errors.Is(err, c.err) {
			t.Errorf("%s: %d %v", c.name, got, err)
		}
	}
}
