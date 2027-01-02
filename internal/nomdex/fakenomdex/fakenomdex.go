// Package fakenomdex is a small Nomdex server for tests
package fakenomdex

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Key is the only one it takes
const Key = "ndx_test"

var readable = regexp.MustCompile(`(?i)^([0-9a-hjkmnp-z]{8}|tt\d+|Q\d+|[a-z]+:.+)$`)

// Entry is sent as it is, with episodes in parts
type Entry map[string]any

// ID makes one up, always the same for a number
func ID(n int) string { return fmt.Sprintf("fake%04d", n) }

// Film has n as its TMDB ID and ttn as its IMDb ID
func Film(n int, title, released string) Entry { return entry(n, "movie", "feature", title, released) }

func Show(n int, title string, episodes ...Entry) Entry {
	e := entry(n, "tv", "series", title, "")
	for i, x := range episodes {
		x["id"], x["part_of"] = fmt.Sprintf("ep%02dx%03d", n, i), map[string]any{"id": ID(n), "title": title}
	}
	e["parts"] = episodes
	return e
}

func Episode(season, number int, title, released string) Entry {
	e := entry(0, "tv", "episode", title, released)
	e["season_number"], e["episode_number"] = season, number
	delete(e, "external_ids")
	return e
}

func entry(n int, kind, what, title, released string) Entry {
	e := Entry{"object": "entry", "id": ID(n), "type": kind, "kind": what, "title": title, "year": nil, "release_date": nil, "duration_seconds": nil,
		"external_ids": map[string][]string{"imdb": {fmt.Sprintf("tt%d", n)}, "tmdb": {fmt.Sprintf("%s:%d", kind, n)}}}
	if released != "" {
		e["release_date"] = released
		e["year"], _ = strconv.Atoi(released[:4])
	}
	return e
}

// With adds or changes fields
func (e Entry) With(more Entry) Entry {
	maps.Copy(e, more)
	return e
}

func (e Entry) is(id string) bool {
	if id = strings.ToLower(id); id == e["id"] {
		return true
	}
	ids, _ := e["external_ids"].(map[string][]string)
	for from, all := range ids {
		for _, x := range all {
			if id == from+":"+x || from == "imdb" && id == x {
				return true
			}
		}
	}
	old, _ := e["merged_ids"].([]string)
	return slices.Contains(old, id)
}

// Lists leave out what only the full entry has
func short(e Entry) Entry {
	e = maps.Clone(e)
	for _, k := range []string{"release_date", "duration_seconds", "external_ids", "parts"} {
		delete(e, k)
	}
	return e
}

// Handler answers everything under /v1
func Handler(entries ...Entry) http.HandlerFunc {
	all := slices.Clone(entries)
	for _, e := range entries {
		eps, _ := e["parts"].([]Entry)
		all = append(all, eps...)
	}
	find := func(id string) Entry {
		if i := slices.IndexFunc(all, func(e Entry) bool { return e.is(id) }); i >= 0 {
			return all[i]
		}
		return nil
	}
	return func(w http.ResponseWriter, r *http.Request) {
		say := func(v any) { json.NewEncoder(w).Encode(v) }
		refuse := func(status int, code string) {
			w.WriteHeader(status)
			say(Entry{"error": Entry{"code": code, "message": "No: " + code}})
		}
		path := strings.TrimPrefix(r.URL.Path, "/v1")
		if path == "" {
			say(Entry{"object": "server", "levels": []string{"lookup", "entries", "search"}, "types": []string{"movie", "tv"}, "key": "required"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+Key {
			refuse(401, "invalid_api_key")
			return
		}
		q := r.URL.Query()
		switch {
		case path == "/search":
			found := []Entry{}
			for _, e := range entries {
				if strings.Contains(strings.ToLower(e["title"].(string)), strings.ToLower(q.Get("q"))) {
					found = append(found, short(e))
				}
			}
			say(Entry{"data": found})
		case path == "/lookup":
			var ask struct{ IDs []string }
			json.NewDecoder(r.Body).Decode(&ask)
			found := []Entry{}
			for _, id := range ask.IDs {
				if e := find(id); e != nil {
					found = append(found, Entry{"query": id, "id": e["id"], "matches": []Entry{short(e)}})
				} else {
					found = append(found, Entry{"query": id, "id": nil, "matches": []Entry{}})
				}
			}
			say(Entry{"data": found})
		case strings.HasPrefix(path, "/entries/"):
			id, parts := strings.CutSuffix(path[9:], "/parts")
			if !readable.MatchString(id) {
				refuse(400, "invalid_id")
				return
			}
			e := find(id)
			if e == nil {
				refuse(404, "not_found")
				return
			}
			if !parts {
				say(e)
				return
			}
			// Pages can be shorter than what was asked for
			eps, _ := e["parts"].([]Entry)
			from, _ := strconv.Atoi(q.Get("cursor"))
			to := min(from+2, len(eps))
			page := Entry{"next_cursor": nil}
			if to < len(eps) {
				page["next_cursor"] = strconv.Itoa(to)
			}
			list := []Entry{}
			for _, x := range eps[from:to] {
				list = append(list, short(x))
			}
			page["data"] = list
			say(page)
		default:
			refuse(404, "not_found")
		}
	}
}
