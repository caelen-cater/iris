package library

import (
	"encoding/binary"
	"io"
	"math"
	"os"
	"time"
)

// Read the length from an mp4 or mkv header, 0 if unknown
func Duration(path string) time.Duration {
	f, err := os.Open(path)
	if err != nil {
		return 0
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return 0
	}
	head := make([]byte, 8)
	if _, err := f.ReadAt(head, 0); err != nil {
		return 0
	}
	if string(head[4:]) == "ftyp" {
		return mp4Duration(f, 0, st.Size())
	}
	if string(head[:4]) == string(ebml) {
		return mkvDuration(f)
	}
	return 0
}

func mp4Duration(r io.ReaderAt, off, end int64) time.Duration {
	b := make([]byte, 40)
	for off+8 <= end {
		n, _ := r.ReadAt(b, off)
		if n < 8 {
			return 0
		}
		box, head := int64(binary.BigEndian.Uint32(b)), int64(8)
		if box == 1 && n >= 16 {
			box, head = int64(binary.BigEndian.Uint64(b[8:])), 16
		}
		if box < head {
			return 0
		}
		switch string(b[4:8]) {
		case "moov":
			return mp4Duration(r, off+head, off+box)
		case "mvhd":
			var scale, units uint64
			switch {
			case n >= 28 && b[8] == 0:
				scale, units = uint64(binary.BigEndian.Uint32(b[20:])), uint64(binary.BigEndian.Uint32(b[24:]))
			case n >= 40 && b[8] == 1:
				scale, units = uint64(binary.BigEndian.Uint32(b[28:])), binary.BigEndian.Uint64(b[32:])
			}
			if scale == 0 {
				return 0
			}
			return time.Duration(float64(units) / float64(scale) * float64(time.Second))
		}
		off += box
	}
	return 0
}

func mkvDuration(r io.ReaderAt) time.Duration {
	n, w, _, err := vint(r, 4)
	if err != nil {
		return 0
	}
	off := 4 + int64(w) + n + 4
	if _, w, _, err = vint(r, off); err != nil {
		return 0
	}
	off += int64(w)
	// Info comes before the first cluster
	for range 50 {
		id, size, data, err := element(r, off)
		if err != nil || id == 0x1F43B675 {
			return 0
		}
		if id == 0x1549A966 {
			return infoDuration(r, data, data+size)
		}
		off = data + size
	}
	return 0
}

func infoDuration(r io.ReaderAt, off, end int64) time.Duration {
	scale, units := 1e6, 0.0
	for off < end {
		id, size, data, err := element(r, off)
		if err != nil || size > 8 && (id == 0x2AD7B1 || id == 0x4489) {
			return 0
		}
		b := make([]byte, 8)
		switch id {
		case 0x2AD7B1:
			r.ReadAt(b[8-size:], data)
			scale = float64(binary.BigEndian.Uint64(b))
		case 0x4489:
			r.ReadAt(b[:size], data)
			if size == 4 {
				units = float64(math.Float32frombits(binary.BigEndian.Uint32(b)))
			} else {
				units = math.Float64frombits(binary.BigEndian.Uint64(b))
			}
		}
		off = data + size
	}
	return time.Duration(units * scale)
}

func element(r io.ReaderAt, off int64) (id uint32, size, data int64, err error) {
	b := make([]byte, 4)
	n, err := r.ReadAt(b, off)
	if n == 0 {
		return 0, 0, 0, err
	}
	w := 1
	for mask := byte(0x80); w <= 4 && b[0]&mask == 0; mask >>= 1 {
		w++
	}
	if w > 4 || n < w {
		return 0, 0, 0, ErrTruncated
	}
	for _, x := range b[:w] {
		id = id<<8 | uint32(x)
	}
	size, sw, _, err := vint(r, off+int64(w))
	return id, size, off + int64(w+sw), err
}
