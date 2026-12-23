package library

import (
	"encoding/binary"
	"os"
)

// Playable says if a player can open what has downloaded so far
func Playable(path string, have int64) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, 16)
	if n, _ := f.ReadAt(b, 0); n < 8 || string(b[4:8]) != "ftyp" {
		return n >= 8
	}
	// Mp4 needs its index, which can be at the end
	for off := int64(0); off+8 <= have; {
		n, _ := f.ReadAt(b, off)
		if n < 8 {
			return false
		}
		box := int64(binary.BigEndian.Uint32(b))
		if box == 1 && n >= 16 {
			box = int64(binary.BigEndian.Uint64(b[8:]))
		}
		switch {
		case string(b[4:8]) == "moov":
			return off+box <= have
		case box < 8:
			return false
		}
		off += box
	}
	return false
}
