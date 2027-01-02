package download

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/caelen-cater/iris/internal/library"
)

var ErrOpen = errors.New("downloaded, but it's open in another program so it can't be moved yet")

// What's known about an unfinished file, kept in a hidden file beside it
type meta struct {
	Size int64  `json:"size"`
	ETag string `json:"etag,omitempty"`
	Ext  string `json:"ext"`
	// Request and stream it came from
	For    string `json:"for,omitempty"`
	Stream string `json:"stream,omitempty"`
	// Hash if it's a torrent. Parts of those arrive early, so only this much can be trusted
	Torrent string `json:"torrent,omitempty"`
	Have    int64  `json:"have,omitempty"`
	// Downloaded and checked, only needs moving
	Done bool `json:"done,omitempty"`
}

func notes(base string) string {
	return filepath.Join(filepath.Dir(base), "."+filepath.Base(base)+".json")
}

func read(base string) (m meta, ok bool) {
	b, err := os.ReadFile(notes(base))
	return m, err == nil && json.Unmarshal(b, &m) == nil && m.Ext != ""
}

func (m meta) write(base string) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return os.WriteFile(notes(base), b, 0o644)
}

// Discard deletes an unfinished file
func Discard(base string) {
	if m, ok := read(base); ok {
		os.Remove(base + m.Ext)
	}
	os.Remove(notes(base))
}

// Delete removes an unfinished file by its path, or says why it can't
func Delete(file string) error {
	err := os.Remove(file)
	if inUse(err) {
		return fmt.Errorf("%s is open in another program, close it and try again", filepath.Base(file))
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	Discard(strings.TrimSuffix(file, filepath.Ext(file)))
	return nil
}

// Have is how much of an unfinished file has downloaded, 0 if it's gone
func Have(file string) int64 {
	st, err := os.Stat(file)
	if err != nil {
		return 0
	}
	if m, ok := read(strings.TrimSuffix(file, filepath.Ext(file))); ok && m.Torrent != "" {
		return m.Have
	}
	return st.Size()
}

func resumable(base, want string) (int64, meta) {
	m, ok := read(base)
	if !ok || m.Size <= 0 || m.For != want || m.Torrent != "" {
		return 0, meta{}
	}
	st, err := os.Stat(base + m.Ext)
	if err != nil || st.Size() > m.Size {
		return 0, meta{}
	}
	return st.Size(), m
}

// Name the stream an unfinished file came from, empty if there isn't one
func Unfinished(base, want string) string {
	if n, m := resumable(base, want); n > 0 {
		return m.Stream
	}
	if m, ok := read(base); ok && m.For == want && m.Have > 0 {
		return m.Stream
	}
	return ""
}

// Find a complete file that still needs moving
func Finished(base, want string) (string, bool) {
	n, m := resumable(base, want)
	return base + m.Ext, m.Done && n == m.Size
}

// Check a complete file and write down that it only needs moving
func finish(base string, o Options) (string, error) {
	m, _ := read(base)
	file := base + m.Ext
	ext, err := library.Verify(file)
	if err == nil && ext != m.Ext {
		if err = os.Rename(file, base+ext); err == nil {
			m.Ext, file = ext, base+ext
		}
	}
	if err == nil && o.Check != nil {
		err = o.Check(file)
	}
	if err != nil {
		Discard(base)
		os.Remove(file)
		return "", err
	}
	st, err := os.Stat(file)
	if err != nil {
		return "", err
	}
	m.Size, m.Done, m.Torrent, m.Have = st.Size(), true, "", 0
	return file, m.write(base)
}

// Make the folder and tell Jellyfin to skip it
func Folder(dir string) error {
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("can't make a folder for unfinished files, change downloading_dir: %w", err)
	}
	return os.WriteFile(filepath.Join(dir, ".ignore"), nil, 0o644)
}

// Move a finished file into place if it's still the right size
func Move(base, want, to string) error {
	from, ok := Finished(base, want)
	if !ok {
		return fmt.Errorf("%s changed after it finished downloading, try again", filepath.Base(base))
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	err := os.Rename(from, to)
	if otherDrive(err) {
		err = carry(from, to)
	}
	if inUse(err) {
		return ErrOpen
	}
	if err != nil {
		return err
	}
	os.Remove(notes(base))
	return nil
}

// Copy between drives, only showing up once complete
func carry(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(filepath.Dir(to), ".iris-*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	_, err = io.Copy(out, in)
	if err := errors.Join(err, out.Chmod(0o644), out.Sync(), out.Close()); err != nil {
		return err
	}
	if err := os.Rename(out.Name(), to); err != nil {
		return err
	}
	in.Close()
	return os.Remove(from)
}
