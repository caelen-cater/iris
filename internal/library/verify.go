package library

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
)

var (
	ErrTruncated = errors.New("file is incomplete")
	ErrNotVideo  = errors.New("file is not a video")
)

var ebml = []byte{0x1A, 0x45, 0xDF, 0xA3}

// Check the video is complete and return its extension
func Verify(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	head := make([]byte, 189)
	n, err := f.ReadAt(head, 0)
	if err != nil && err != io.EOF {
		return "", err
	}
	head = head[:n]
	ext := Sniff(head)
	switch ext {
	case "":
		return "", ErrNotVideo
	case ".mkv":
		return ext, checkMKV(f, st.Size())
	case ".mp4":
		return ext, checkMP4(f, st.Size())
	case ".avi":
		if int64(binary.LittleEndian.Uint32(head[4:]))+8 > st.Size() {
			return ext, ErrTruncated
		}
	}
	return ext, nil
}

// Tell the format from the first 189 bytes, empty if it isn't a video
func Sniff(head []byte) string {
	switch {
	case bytes.HasPrefix(head, ebml):
		return ".mkv"
	case len(head) >= 8 && string(head[4:8]) == "ftyp":
		return ".mp4"
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "AVI ":
		return ".avi"
	case len(head) >= 189 && head[0] == 0x47 && head[188] == 0x47:
		return ".ts"
	}
	return ""
}

// Compare declared size with file size
func checkMKV(r io.ReaderAt, size int64) error {
	n, w, _, err := vint(r, 4)
	if err != nil {
		return ErrTruncated
	}
	off := 4 + int64(w) + n
	id := make([]byte, 4)
	if _, err := r.ReadAt(id, off); err != nil {
		return ErrTruncated
	}
	if !bytes.Equal(id, []byte{0x18, 0x53, 0x80, 0x67}) {
		return fmt.Errorf("%w: no segment after the header", ErrNotVideo)
	}
	n, w, unknown, err := vint(r, off+4)
	if err != nil {
		return ErrTruncated
	}
	// Size left open by live recordings
	if unknown {
		return nil
	}
	if off+4+int64(w)+n > size {
		return ErrTruncated
	}
	return nil
}

func vint(r io.ReaderAt, off int64) (val int64, width int, unknown bool, err error) {
	b := make([]byte, 8)
	n, err := r.ReadAt(b, off)
	if n == 0 {
		return 0, 0, false, err
	}
	width = 1
	for mask := byte(0x80); mask != 0 && b[0]&mask == 0; mask >>= 1 {
		width++
	}
	if width > 8 || n < width {
		return 0, 0, false, ErrTruncated
	}
	v := uint64(b[0]) & (0xFF >> width)
	for _, x := range b[1:width] {
		v = v<<8 | uint64(x)
	}
	return int64(v), width, v == 1<<(7*width)-1, nil
}

// Add up top level boxes
func checkMP4(r io.ReaderAt, size int64) error {
	moov := false
	b := make([]byte, 16)
	for off := int64(0); off+8 <= size; {
		n, _ := r.ReadAt(b, off)
		if n < 8 {
			return ErrTruncated
		}
		if string(b[4:8]) == "moov" {
			moov = true
		}
		box := int64(binary.BigEndian.Uint32(b))
		if box == 0 {
			break
		}
		if box == 1 {
			if n < 16 {
				return ErrTruncated
			}
			box = int64(binary.BigEndian.Uint64(b[8:]))
		}
		if box < 8 {
			return fmt.Errorf("%w: broken mp4", ErrNotVideo)
		}
		if box > size-off {
			return ErrTruncated
		}
		off += box
	}
	if !moov {
		return ErrTruncated
	}
	return nil
}
