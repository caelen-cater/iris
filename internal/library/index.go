package library

import (
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/caelen-cater/iris/internal/nomdex"
)

// Match the last bracket, titles can have their own
var (
	idPattern = regexp.MustCompile(`\[([0-9a-z]+)\]$`)
	// Older files have TMDB IDs, or IMDb ones from v1
	oldID     = regexp.MustCompile(`^(tt)?\d+$`)
	epPattern = regexp.MustCompile(` - S(\d+)E(\d+) - `)
)

type Entry struct {
	Path    string
	ID      string
	Movie   bool
	Season  int
	Episode int
}

// Ask gives the ID to look this up with
func (e Entry) Ask() string {
	k := nomdex.TV
	if e.Movie {
		k = nomdex.Movie
	}
	return nomdex.Ask(k, e.ID)
}

func ParseName(path string) (e Entry, ok bool) {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".mkv", ".mp4", ".avi", ".ts":
	default:
		return e, false
	}
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	id := idPattern.FindStringSubmatch(name)
	if id == nil || !oldID.MatchString(id[1]) && !nomdex.IsID(id[1]) {
		return e, false
	}
	e = Entry{Path: path, ID: id[1], Movie: true}
	if m := epPattern.FindStringSubmatch(name); m != nil {
		e.Movie = false
		e.Season, _ = strconv.Atoi(m[1])
		e.Episode, _ = strconv.Atoi(m[2])
	}
	return e, true
}

type Index []Entry

func Scan(dir string) (Index, error) {
	var ix Index
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		if e, ok := ParseName(p); ok {
			ix = append(ix, e)
		}
		return nil
	})
	return ix, err
}

func (ix Index) match(m nomdex.Media, e Entry) bool {
	return e.Movie == (m.Kind == nomdex.Movie) && m.Is(e.ID)
}

func (ix Index) Movie(m nomdex.Media) (Entry, bool) {
	for _, e := range ix {
		if ix.match(m, e) {
			return e, true
		}
	}
	return Entry{}, false
}

func (ix Index) Episode(m nomdex.Media, season, ep int) (Entry, bool) {
	for _, e := range ix {
		if ix.match(m, e) && e.Season == season && e.Episode == ep {
			return e, true
		}
	}
	return Entry{}, false
}

// Folder is where a show already is, empty if it isn't there or has no folder of its own
func (ix Index) Folder(m nomdex.Media) string {
	for _, e := range ix {
		season := path.Dir(filepath.ToSlash(e.Path))
		if show := path.Dir(season); ix.match(m, e) && path.Base(season) == fmt.Sprintf("Season %d", e.Season) && show != "." {
			return show
		}
	}
	return ""
}
