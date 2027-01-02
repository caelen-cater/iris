package library

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"os"
	"strings"

	"github.com/caelen-cater/iris/internal/lang"
)

type box struct {
	kind string
	data []byte
	// Where the data starts in the file
	at int64
}

func preferMP4(f *os.File, have int64, want map[int][]string) (ready, changed bool, err error) {
	var moov box
	b := make([]byte, 16)
	for off := int64(0); moov.kind == ""; {
		if off+16 > have {
			return false, false, nil
		}
		if _, err := f.ReadAt(b, off); err != nil {
			return true, false, err
		}
		size, head := int64(binary.BigEndian.Uint32(b)), int64(8)
		if size == 1 {
			size, head = int64(binary.BigEndian.Uint64(b[8:])), 16
		}
		if size < head {
			return true, false, errTracks
		}
		if string(b[4:8]) == "moov" {
			if size > 4*roomy {
				return true, false, errTracks
			}
			if off+size > have {
				return false, false, nil
			}
			moov = box{"moov", make([]byte, size-head), off + head}
			if _, err := f.ReadAt(moov.data, moov.at); err != nil {
				return true, false, err
			}
		}
		off += size
	}
	var ts []track
	// The byte that says if a track is on
	var flags []int64
	var was []byte
	for _, t := range moov.find("trak") {
		for _, h := range t.find("tkhd") {
			if len(h.data) > 4 {
				ts, flags, was = append(ts, t.describe(h.data[3]&1 == 1)), append(flags, h.at+3), append(was, h.data[3])
			}
		}
	}
	on, changed := choose(ts, want)
	for i := range ts {
		if on[i] != ts[i].on {
			if _, err := f.WriteAt([]byte{was[i] ^ 1}, flags[i]); err != nil {
				return true, true, err
			}
		}
	}
	return true, changed, nil
}

// Boxes with this name right inside another
func (b box) find(kind string) (out []box) {
	for off := 0; off+8 <= len(b.data); {
		size, head := int(binary.BigEndian.Uint32(b.data[off:])), 8
		if size == 0 {
			size = len(b.data) - off
		}
		if size < head || size > len(b.data)-off {
			break
		}
		if string(b.data[off+4:off+8]) == kind {
			out = append(out, box{kind, b.data[off+head : off+size], b.at + int64(off+head)})
		}
		off += size
	}
	return out
}

func (b box) describe(on bool) track {
	t := track{on: on}
	code, region, name := "", "", ""
	for _, m := range b.find("mdia") {
		for _, h := range m.find("hdlr") {
			if len(h.data) < 24 {
				continue
			}
			switch string(h.data[8:12]) {
			case "soun":
				t.kind = audio
			case "sbtl", "subt":
				t.kind = subs
			}
			name = text(h.data[24:])
		}
		for _, h := range m.find("mdhd") {
			at := 20
			if len(h.data) > 0 && h.data[0] == 1 {
				at = 32
			}
			// Three letters in five bits each
			if len(h.data) >= at+2 {
				if v := binary.BigEndian.Uint16(h.data[at:]); v >= 0x400 {
					code = string([]byte{byte(v>>10&31) + 0x60, byte(v>>5&31) + 0x60, byte(v&31) + 0x60})
				}
			}
		}
		for _, h := range m.find("elng") {
			if len(h.data) > 4 {
				region = text(h.data[4:])
			}
		}
	}
	for _, u := range b.find("udta") {
		for _, n := range u.find("name") {
			name = cmp.Or(text(n.data), name)
		}
	}
	t.rank = rank(name)
	t.lang = lang.Track(cmp.Or(region, code), name)
	return t
}

func text(b []byte) string {
	b, _, _ = bytes.Cut(b, []byte{0})
	return strings.TrimSpace(string(b))
}
