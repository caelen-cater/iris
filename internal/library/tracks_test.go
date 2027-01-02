package library

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type sample struct {
	kind       int
	code, name string
	// 1 is on, 0 is off and -1 doesn't say
	flag int
}

func elem(id uint32, data ...[]byte) []byte { return wrap(nil, node{id, slices.Concat(data...)}, 1) }

// Build a video with these tracks and this many bytes of padding after them
func matroska(t *testing.T, sum bool, pad int, ss ...sample) string {
	t.Helper()
	var all []node
	if sum {
		all = append(all, node{idCRC, make([]byte, 4)})
	}
	for i, s := range ss {
		e := []node{{0xD7, []byte{byte(i + 1)}}, {idKind, []byte{byte(s.kind)}}}
		if s.code != "" {
			e = append(e, node{idLang, []byte(s.code)})
		}
		if s.name != "" {
			e = append(e, node{idName, []byte(s.name)})
		}
		if s.flag >= 0 {
			e = append(e, node{idDefault, []byte{byte(s.flag)}})
		}
		all = append(all, node{idEntry, join(e)})
	}
	body := slices.Concat(elem(0x114D9B74, []byte("seek")), elem(0x1549A966), elem(idTracks, join(all)))
	if pad > 0 {
		body = append(body, elem(idVoid, make([]byte, pad-2))...)
	}
	body = append(body, elem(0x1F43B675, bytes.Repeat([]byte("video"), 50))...)
	p := filepath.Join(t.TempDir(), "film.mkv")
	if err := os.WriteFile(p, append(elem(0x1A45DFA3, []byte("x")), elem(idSegment, body)...), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// List the tracks in order, with a star on the ones that are on
func listed(t *testing.T, path string) string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, _ := f.Stat()
	at, room, _, err := findTracks(f, st.Size())
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, room)
	f.ReadAt(b, at)
	top, err := nodes(b)
	if err != nil {
		t.Fatal(err)
	}
	all, err := nodes(top[0].data)
	if err != nil {
		t.Fatal(err)
	}
	if all[0].id == idCRC && !bytes.Equal(join(all), top[0].data) {
		t.Error("checksum is wrong")
	}
	var out []string
	for _, n := range all {
		if n.id != idEntry {
			continue
		}
		e, _ := nodes(n.data)
		s := fmt.Sprint(e[0].data[0])
		if describe(e).on {
			s += "*"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func TestPreferMKV(t *testing.T) {
	en := []string{"en"}
	for _, c := range []struct {
		name        string
		sum         bool
		pad         int
		tracks      []sample
		audio, subs []string
		want        string
	}{
		{"changes what's there", true, 0, []sample{{1, "", "", 1}, {2, "jpn", "", 1}, {2, "eng", "", 0}, {17, "ger", "", 1}, {17, "eng", "", 0}}, en, en, "1* 2 3* 4 5*"},
		{"adds to the padding", false, 40, []sample{{1, "", "", -1}, {2, "jpn", "", -1}, {2, "eng", "", -1}}, en, nil, "1* 2 3*"},
		{"only just fits", false, 3, []sample{{2, "jpn", "", -1}, {2, "eng", "", -1}}, en, nil, "1 2*"},
		{"no room for padding", false, 4, []sample{{2, "jpn", "", -1}, {2, "eng", "", -1}}, en, nil, "1 2*"},
		{"takes the checksum's place", true, 0, []sample{{2, "jpn", "", -1}, {2, "eng", "", -1}}, en, nil, "1 2*"},
		{"moves them up without room", false, 0, []sample{{1, "", "", -1}, {2, "jpn", "", -1}, {17, "ger", "", -1}, {2, "eng", "", -1}, {17, "fre", "", 1}, {17, "eng", "", 0}}, en, en, "1* 4* 6* 2* 3* 5"},
		{"goes in order", false, 0, []sample{{2, "fre", "", 1}, {2, "ger", "", 0}, {2, "jpn", "", 0}}, []string{"en", "ja", "de"}, nil, "1 2 3*"},
		{"leaves languages it can't find", false, 0, []sample{{2, "jpn", "", 1}, {17, "ger", "", 1}, {17, "eng", "", 0}}, en, en, "1* 2 3*"},
		{"leaves what wasn't asked for", false, 0, []sample{{2, "jpn", "", 1}, {2, "eng", "", 0}, {17, "ger", "", 1}, {17, "eng", "", 0}}, en, nil, "1 2* 3* 4"},
		{"skips commentary and signs", false, 0, []sample{{2, "eng", "Director's Commentary", 1}, {2, "eng", "Surround", 0}, {17, "eng", "Signs & Songs", 1}, {17, "eng", "SDH", 0}, {17, "eng", "Full, with signs", 0}}, en, en, "1 2* 3 4 5*"},
		{"takes signs if that's all there is", false, 0, []sample{{17, "ger", "", 1}, {17, "eng", "Forced", 0}}, nil, en, "1 2*"},
		{"goes by name", false, 0, []sample{{2, "jpn", "", 1}, {2, "und", "eng", 0}, {17, "und", "German", 1}, {17, "und", "English", 0}}, en, en, "1 2* 3 4*"},
		{"no language means English", false, 0, []sample{{2, "jpn", "", 1}, {2, "", "", 0}}, en, nil, "1 2*"},
		{"keeps the one that's on", false, 0, []sample{{2, "eng", "Stereo", 0}, {2, "eng", "Surround", 1}}, en, nil, "1 2*"},
	} {
		p := matroska(t, c.sum, c.pad, c.tracks...)
		before, _ := os.ReadFile(p)
		for range 2 {
			if ready, err := Prefer(p, int64(len(before)), c.audio, c.subs); !ready || err != nil {
				t.Errorf("%s: %v %v", c.name, ready, err)
			}
			if got := listed(t, p); got != c.want {
				t.Errorf("%s: %s instead of %s", c.name, got, c.want)
			}
		}
		after, _ := os.ReadFile(p)
		end := bytes.Index(before, []byte("videovideo"))
		if len(after) != len(before) || !bytes.Equal(after[end:], before[end:]) || checkMKV(bytes.NewReader(after), int64(len(after))) != nil {
			t.Errorf("%s: changed more than the tracks", c.name)
		}
	}
}

func TestPreferWhileDownloading(t *testing.T) {
	p := matroska(t, false, 0, sample{2, "jpn", "", 1}, sample{2, "eng", "", 0})
	whole, _ := os.ReadFile(p)
	end := bytes.Index(whole, []byte("videovideo"))
	was := false
	for n := 0; n <= len(whole); n++ {
		os.WriteFile(p, whole[:n], 0o644)
		ready, err := Prefer(p, int64(n), []string{"en"}, nil)
		if err != nil {
			t.Fatal(n, err)
		}
		if was && !ready || ready && n < end || !ready && n > end+20 {
			t.Errorf("ready is %v at %d of %d", ready, n, end)
		}
		was = ready
		if b, _ := os.ReadFile(p); ready == bytes.Equal(b, whole[:n]) {
			t.Errorf("changed %v at %d", !ready, n)
		}
	}
}

func TestPreferMP4(t *testing.T) {
	atom := func(kind string, data ...[]byte) []byte {
		b := slices.Concat(data...)
		return append(append(binary.BigEndian.AppendUint32(nil, uint32(len(b)+8)), kind...), b...)
	}
	trak := func(kind, code, name string, on byte) []byte {
		c := uint16(code[0]-0x60)<<10 | uint16(code[1]-0x60)<<5 | uint16(code[2]-0x60)
		return atom("trak", atom("tkhd", []byte{0, 0, 0, 6 | on}, make([]byte, 80)), atom("mdia",
			atom("mdhd", make([]byte, 20), binary.BigEndian.AppendUint16(nil, c), []byte{0, 0}),
			atom("hdlr", make([]byte, 8), []byte(kind), make([]byte, 12), []byte(name+"\x00"))))
	}
	moov := atom("moov", atom("mvhd", make([]byte, 100)), trak("vide", "und", "", 1), trak("soun", "jpn", "", 1), trak("soun", "eng", "", 0),
		trak("sbtl", "eng", "Forced", 1), trak("sbtl", "und", "English", 0), trak("text", "eng", "Chapters", 0))
	for _, b := range [][]byte{
		slices.Concat(atom("ftyp", []byte("isom")), moov, atom("mdat", make([]byte, 100))),
		slices.Concat(atom("ftyp", []byte("isom")), atom("mdat", make([]byte, 100)), moov),
	} {
		p := filepath.Join(t.TempDir(), "film.mp4")
		os.WriteFile(p, b, 0o644)
		if ready, err := Prefer(p, 200, []string{"en"}, []string{"en"}); ready || err != nil {
			t.Error(ready, err)
		}
		if ready, err := Prefer(p, int64(len(b)), []string{"en"}, []string{"en"}); !ready || err != nil {
			t.Error(ready, err)
		}
		got, _ := os.ReadFile(p)
		var on []byte
		for x := got; ; {
			_, rest, ok := bytes.Cut(x, []byte("tkhd"))
			if !ok {
				break
			}
			on, x = append(on, rest[3]), rest
		}
		if !bytes.Equal(on, []byte{7, 6, 7, 6, 7, 6}) || len(got) != len(b) {
			t.Error(on)
		}
	}
}

func TestPreferLeavesOthers(t *testing.T) {
	good := matroska(t, true, 20, sample{2, "jpn", "", 1}, sample{2, "eng", "", -1})
	b, _ := os.ReadFile(good)
	p := filepath.Join(t.TempDir(), "x")
	// Nothing broken should crash it or make a file longer
	for i := range b {
		for _, v := range []byte{0, 1, 0x7F, 0x80, 0xFF} {
			c := slices.Clone(b)
			c[i] = v
			os.WriteFile(p, c, 0o644)
			Prefer(p, int64(len(c)), []string{"en"}, []string{"en"})
			if st, _ := os.Stat(p); st.Size() != int64(len(b)) {
				t.Fatalf("changed size with %x at %d", v, i)
			}
		}
	}
	for _, s := range []string{"", "RIFF1234AVI ", "\x00\x00\x00\x00ftyp", "\x00\x00\x00\x08ftyp\x00\x00\x00\x01moov\xff\xff\xff\xff\xff\xff\xff\xff"} {
		os.WriteFile(p, []byte(s), 0o644)
		Prefer(p, int64(len(s)), []string{"en"}, nil)
		if b, _ := os.ReadFile(p); string(b) != s {
			t.Errorf("changed %q", s)
		}
	}
}
