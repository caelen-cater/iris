package library

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"github.com/caelen-cater/iris/internal/tmdb"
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

// Extension is added after download
func MoviePath(dir string, m tmdb.Media) string {
	name := clean(m.Title)
	if m.Year != "" {
		name += " (" + m.Year + ")"
	}
	return filepath.Join(dir, fmt.Sprintf("%s [%d]", name, m.ID))
}

func EpisodePath(dir string, m tmdb.Media, ep tmdb.Episode) string {
	show := clean(m.Title)
	name := ep.Name
	if name == "" {
		name = fmt.Sprintf("Episode %d", ep.Number)
	}
	return filepath.Join(dir,
		fmt.Sprintf("%s [%d]", show, m.ID),
		fmt.Sprintf("Season %d", ep.Season),
		fmt.Sprintf("%s - S%02dE%02d - %s [%d]", show, ep.Season, ep.Number, clean(name), m.ID))
}
