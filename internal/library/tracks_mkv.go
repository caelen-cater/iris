package library

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"slices"

	"github.com/caelen-cater/iris/internal/lang"
)

const (
	idSegment  = 0x18538067
	idTracks   = 0x1654AE6B
	idEntry    = 0xAE
	idKind     = 0x83
	idDefault  = 0x88
	idForced   = 0x55AA
	idDeaf     = 0x55AB
	idBlind    = 0x55AC
	idComments = 0x55AF
	idName     = 0x536E
	idLang     = 0x22B59C
	idBCP47    = 0x22B59D
	idVoid     = 0xEC
	idCRC      = 0xBF
)

type node struct {
	id   uint32
	data []byte
}

var errTracks = errors.New("can't read the list of tracks")

func preferMKV(f *os.File, have int64, want map[int][]string) (ready, changed bool, err error) {
	at, room, ready, err := findTracks(f, have)
	if room == 0 {
		return ready, false, err
	}
	old := make([]byte, room)
	if _, err := f.ReadAt(old, at); err != nil {
		return true, false, err
	}
	out, err := retrack(old, want)
	if err != nil || out == nil {
		return true, false, err
	}
	_, err = f.WriteAt(out, at)
	return true, true, err
}

// Find the list of tracks, and how much can be written over including any padding after it
func findTracks(r io.ReaderAt, have int64) (at, room int64, ready bool, err error) {
	n, w, _, err := vint(r, 4)
	if err != nil {
		return 0, 0, false, nil
	}
	off := 4 + int64(w) + n
	id, size, data, err := element(r, off)
	if err != nil {
		return 0, 0, false, nil
	}
	if id != idSegment {
		return 0, 0, true, errTracks
	}
	last := data + size
	for off = data; ; off = data + size {
		// Needs the start of whatever comes next too
		if off+12 > have {
			return 0, 0, false, nil
		}
		if id, size, data, err = element(r, off); err != nil {
			return 0, 0, true, errTracks
		}
		if id == idTracks {
			break
		}
		if _, _, open, err := vint(r, off+int64(width(id))); err != nil || open {
			return 0, 0, true, errTracks
		}
	}
	end := data + size
	if size > roomy {
		return 0, 0, true, errTracks
	}
	if end > have || end < last && end+12 > have {
		return 0, 0, false, nil
	}
	if id, size, data, err := element(r, end); err == nil && id == idVoid && size < roomy && data+size <= have {
		end = data + size
	}
	return off, end - off, true, nil
}

// Write the list again with other tracks on, nil if it's already right
func retrack(old []byte, want map[int][]string) ([]byte, error) {
	top, err := nodes(old)
	if err != nil || len(top) == 0 {
		return nil, errTracks
	}
	all, err := nodes(top[0].data)
	if err != nil {
		return nil, err
	}
	var ts []track
	var entries [][]node
	var where []int
	for i, n := range all {
		if n.id != idEntry {
			continue
		}
		e, err := nodes(n.data)
		if err != nil {
			return nil, err
		}
		ts, entries, where = append(ts, describe(e)), append(entries, e), append(where, i)
	}
	on, changed := choose(ts, want)
	if !changed {
		return nil, nil
	}
	build := func(add bool) []node {
		out := slices.Clone(all)
		for i, e := range entries {
			if on[i] != ts[i].on {
				out[where[i]].data = join(turn(e, on[i], add))
			}
		}
		return out
	}
	out := build(true)
	if b := frame(join(out), len(old)); b != nil {
		return b, nil
	}
	// Checksums are optional, and make room for two more
	out = slices.DeleteFunc(out, func(n node) bool { return n.id == idCRC || n.id == idVoid })
	if b := frame(join(out), len(old)); b != nil {
		return b, nil
	}
	// Players go for the first one when several are on, so move it up instead
	out = build(false)
	for i := range entries {
		first := slices.IndexFunc(ts, func(t track) bool { return t.kind == ts[i].kind })
		if on[i] && first < i && len(want[ts[i].kind]) > 0 && pick(ts, ts[i].kind, want[ts[i].kind]) == i {
			moved := out[where[i]]
			out = slices.Insert(slices.Delete(out, where[i], where[i]+1), where[first], moved)
		}
	}
	if b := frame(join(out), len(old)); b != nil {
		return b, nil
	}
	return nil, errors.New("there's no room to change the default track")
}

func describe(e []node) track {
	t := track{on: true}
	code, name, region := "", "", ""
	flag := func(n node) bool { return number(n.data) != 0 }
	listed := false
	worst := 0
	for _, n := range e {
		switch n.id {
		case idKind:
			t.kind = int(number(n.data))
		case idDefault:
			// On unless it says otherwise
			t.on = len(n.data) == 0 || flag(n)
		case idLang:
			code, listed = text(n.data), true
		case idBCP47:
			region, listed = text(n.data), true
		case idName:
			name = text(n.data)
		case idComments, idBlind:
			if flag(n) {
				worst = max(worst, 3)
			}
		case idForced:
			if flag(n) {
				worst = max(worst, 2)
			}
		case idDeaf:
			if flag(n) {
				worst = max(worst, 1)
			}
		}
	}
	t.rank = max(worst, rank(name))
	t.lang = lang.Track(cmp.Or(region, code), name)
	// Leaving it out means English
	if t.lang == "" && !listed {
		t.lang = "en"
	}
	return t
}

// Turn a track on or off, which only needs writing down if it says so already or is off
func turn(e []node, on, add bool) []node {
	v := []byte{0}
	if on {
		v[0] = 1
	}
	e = slices.Clone(e)
	for i, n := range e {
		if n.id == idDefault {
			// Keep it the same size
			e[i].data = append(make([]byte, max(len(n.data)-1, 0)), v...)
			return e
		}
	}
	if add {
		e = append(e, node{idDefault, v})
	}
	return e
}

func nodes(b []byte) (out []node, err error) {
	r := bytes.NewReader(b)
	for off := int64(0); off < int64(len(b)); {
		id, size, data, err := element(r, off)
		if err != nil || size < 0 || data+size > int64(len(b)) {
			return nil, errTracks
		}
		out = append(out, node{id, b[data : data+size]})
		off = data + size
	}
	return out, nil
}

// Put elements back together with the checksum put right
func join(ns []node) (out []byte) {
	for i, n := range ns {
		if i == 0 && n.id == idCRC {
			continue
		}
		out = wrap(out, n, 1)
	}
	if len(ns) > 0 && ns[0].id == idCRC {
		sum := binary.LittleEndian.AppendUint32(nil, crc32.ChecksumIEEE(out))
		out = append(wrap(nil, node{idCRC, sum}, 1), out...)
	}
	return out
}

// Add an element with at least this many bytes for its size
func wrap(out []byte, n node, size int) []byte {
	for size < 8 && len(n.data) >= 1<<(7*size)-1 {
		size++
	}
	id := binary.BigEndian.AppendUint32(nil, n.id)
	out = append(out, id[4-width(n.id):]...)
	v := binary.BigEndian.AppendUint64(nil, uint64(len(n.data))|1<<(7*size))
	return append(append(out, v[8-size:]...), n.data...)
}

func number(b []byte) (n uint64) {
	for _, x := range b {
		n = n<<8 | uint64(x)
	}
	return n
}

func width(id uint32) int {
	n := 1
	for ; id > 0xFF; id >>= 8 {
		n++
	}
	return n
}

// Fill this much room exactly with the list of tracks and padding, nil if it doesn't fit
func frame(tracks []byte, room int) []byte {
	for size := 1; size <= 8; size++ {
		out := wrap(nil, node{idTracks, tracks}, size)
		switch gap := room - len(out); {
		case gap < 0:
			return nil
		case gap == 0:
			return out
		case gap == 1:
			// Padding needs two, so use a longer size
		case gap < 128:
			return wrap(out, node{idVoid, make([]byte, gap-2)}, 1)
		default:
			return wrap(out, node{idVoid, make([]byte, gap-9)}, 8)
		}
	}
	return nil
}
