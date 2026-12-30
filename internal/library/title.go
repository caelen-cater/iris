package library

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var yearPattern = regexp.MustCompile(` \(\d{4}\)$`)

// Title is the film or show a file belongs to, with the year for films
func (e Entry) Title() string {
	name := strings.TrimSuffix(filepath.Base(e.Path), filepath.Ext(e.Path))
	if at := epPattern.FindStringIndex(name); at != nil && !e.Movie {
		return name[:at[0]]
	}
	return strings.TrimSpace(idPattern.ReplaceAllString(name, ""))
}

// Some characters can't be in file names, so only compare letters and numbers
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

// Titled keeps the files of one film or show, by its title or TMDB ID
func (ix Index) Titled(want string) (Index, error) {
	w := plain(want)
	var same, byID Index
	var close []string
	for _, e := range ix {
		t := e.Title()
		switch {
		case w == "":
		case plain(t) == w, plain(yearPattern.ReplaceAllString(t, "")) == w:
			same = append(same, e)
		case e.ID == strings.TrimSpace(want):
			byID = append(byID, e)
		case strings.Contains(plain(t), w) && !slices.Contains(close, t):
			close = append(close, t)
		}
	}
	switch {
	case len(same) > 0:
		return same, nil
	case len(byID) > 0:
		return byID, nil
	case len(close) > 0:
		return nil, fmt.Errorf("nothing in your library is called %q, did you mean: %s", want, strings.Join(close[:min(len(close), 5)], ", "))
	}
	return nil, fmt.Errorf("nothing in your library is called %q", want)
}
