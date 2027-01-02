package library

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/caelen-cater/iris/internal/nomdex"
)

var badChars = regexp.MustCompile(`[<>:"/\\|?*]`)

func clean(s string) string {
	s = badChars.ReplaceAllString(s, "-")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	// Stay under the 255 byte filename limit
	for len(s) > 90 {
		r := []rune(s)
		s = string(r[:len(r)-1])
	}
	s = strings.Trim(s, " .")
	if s == "" {
		return "Untitled"
	}
	return s
}

// Each type of media has its own folder
var folders = map[nomdex.Kind]string{nomdex.Movie: "Movies", nomdex.TV: "TV Shows"}

// Extension is added after download
func MoviePath(dir string, m nomdex.Media) string {
	name := clean(m.Title)
	if m.Year != "" {
		name += " (" + m.Year + ")"
	}
	name = fmt.Sprintf("%s [%s]", name, m.ID)
	return filepath.Join(dir, folders[nomdex.Movie], name, name)
}

func EpisodePath(dir string, m nomdex.Media, ep nomdex.Episode) string {
	return InShow(filepath.Join(dir, folders[nomdex.TV], fmt.Sprintf("%s [%s]", clean(m.Title), m.ID)), m, ep)
}

// InShow names an episode inside the folder for its show
func InShow(dir string, m nomdex.Media, ep nomdex.Episode) string {
	name := ep.Name
	if name == "" {
		name = fmt.Sprintf("Episode %d", ep.Number)
	}
	return filepath.Join(dir,
		fmt.Sprintf("Season %d", ep.Season),
		fmt.Sprintf("%s - S%02dE%02d - %s [%s]", clean(m.Title), ep.Season, ep.Number, clean(name), m.ID))
}
