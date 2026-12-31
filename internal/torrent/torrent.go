// Package torrent reads torrents from add-ons and picks the right file in them
package torrent

import (
	"encoding/base32"
	"encoding/hex"
	"errors"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type Torrent struct {
	Hash     string // Always 40 hex characters
	Trackers []string
	// Where the add-on says the video is, -1 if it doesn't
	Index int
	File  string
	// Only set for episodes
	Season, Episode int
}

type File struct {
	Path string
	Size int64
}

var (
	ErrNoVideo   = errors.New("the torrent has no video in it")
	ErrNoEpisode = errors.New("the torrent doesn't have this episode")
)

// Hash reads a hash in either format, empty if it isn't one
func Hash(s string) string {
	switch len(s) {
	case 40:
		if _, err := hex.DecodeString(s); err == nil {
			return strings.ToLower(s)
		}
	case 32:
		if b, err := base32.StdEncoding.DecodeString(strings.ToUpper(s)); err == nil {
			return hex.EncodeToString(b)
		}
	}
	return ""
}

// Magnet reads a magnet link
func Magnet(link string) (Torrent, bool) {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "magnet" {
		return Torrent{}, false
	}
	q := u.Query()
	for _, x := range q["xt"] {
		if h := Hash(strings.TrimPrefix(x, "urn:btih:")); h != "" {
			return Torrent{Hash: h, Trackers: q["tr"], Index: -1}, true
		}
	}
	return Torrent{}, false
}

func (t Torrent) Magnet() string {
	m := "magnet:?xt=urn:btih:" + t.Hash
	for _, tr := range t.Trackers {
		m += "&tr=" + url.QueryEscape(tr)
	}
	return m
}

func video(name string) bool {
	return slices.Contains([]string{".mkv", ".mp4", ".m4v", ".mov", ".webm", ".avi", ".ts"}, strings.ToLower(path.Ext(name)))
}

var numbered = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:s(\d{1,2})[ ._-]*e(\d{1,3})|(\d{1,2})x(\d{2,3}))(?:[^0-9]|$)`)

// Read the season and episode from a file name
func number(name string) (season, ep int, ok bool) {
	m := numbered.FindStringSubmatch(path.Base(name))
	if m == nil {
		return 0, 0, false
	}
	season, _ = strconv.Atoi(m[1] + m[3])
	ep, _ = strconv.Atoi(m[2] + m[4])
	return season, ep, true
}

// Pick finds the video that was asked for
func (t Torrent) Pick(files []File) (int, error) {
	var videos, exact []int
	for i, f := range files {
		if !video(f.Path) {
			continue
		}
		if t.File != "" && path.Base(f.Path) == path.Base(t.File) {
			return i, nil
		}
		if t.Episode > 0 {
			s, e, ok := number(f.Path)
			if ok && s == t.Season && e == t.Episode {
				exact = append(exact, i)
			}
			// Skip files that say they're another episode
			if ok {
				continue
			}
		}
		videos = append(videos, i)
	}
	biggest := func(a, b int) int { return int(min(1, max(-1, files[a].Size-files[b].Size))) }
	switch {
	case slices.Contains(videos, t.Index), slices.Contains(exact, t.Index):
		return t.Index, nil
	case len(exact) > 0:
		return slices.MaxFunc(exact, biggest), nil
	case len(videos) == 1, len(videos) > 0 && t.Episode == 0:
		return slices.MaxFunc(videos, biggest), nil
	case t.Episode > 0 && slices.ContainsFunc(files, func(f File) bool { return video(f.Path) }):
		return 0, ErrNoEpisode
	}
	return 0, ErrNoVideo
}
