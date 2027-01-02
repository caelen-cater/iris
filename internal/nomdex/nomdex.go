package nomdex

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/netx"
)

var ErrNotFound = errors.New("not found")

type Kind string

const (
	Movie Kind = "movie"
	TV    Kind = "tv"
)

type Media struct {
	Kind    Kind
	ID      string
	Title   string
	Year    string
	IMDB    string
	TMDB    int
	Seasons []int
	Minutes int
	// No more episodes are coming
	Ended bool
	// Other IDs its files can be named with
	Old []string
}

func (m Media) Name() string {
	if m.Year == "" {
		return m.Title
	}
	return m.Title + " (" + m.Year + ")"
}

// Split takes the year back off a title made by Name
func (m Media) Split() Media {
	if p := named.FindStringSubmatch(m.Title); p != nil {
		m.Title, m.Year = p[1], p[2]
	}
	return m
}

// Is checks an ID from a file name
func (m Media) Is(id string) bool {
	return id != "" && (id == m.ID || id == m.IMDB || id == strconv.Itoa(m.TMDB) || slices.Contains(m.Old, id))
}

var (
	named  = regexp.MustCompile(`^(.+) \((\d{4})\)$`)
	shape  = regexp.MustCompile(`^[0-9a-hjkmnp-z]{8}$`)
	plain  = regexp.MustCompile(`^(\d+|[a-z]+|q\d+)$`)
	number = regexp.MustCompile(`^[1-9]\d{0,9}$`)
	link   = regexp.MustCompile(`^(https?://|[a-z]+:)\S+$`)
	others = regexp.MustCompile(`^(tt\d{7,}|Q\d+)$`)
)

// IsID checks the format, they never look like a word or a number
func IsID(s string) bool { return shape.MatchString(s) && !plain.MatchString(s) }

// Ask adds the source to TMDB numbers, since Nomdex needs it
func Ask(k Kind, id string) string {
	if number.MatchString(id) {
		return fmt.Sprintf("tmdb:%s:%s", k, id)
	}
	return id
}

type Episode struct {
	ID     string
	Season int
	Number int
	Name   string
	Year   int
	// Lists leave these two out
	Aired   string
	Minutes int
}

type Client struct {
	Base string
	Key  string
	HTTP *http.Client
	// How long to retry while offline
	Patience time.Duration
	// Host of a server used instead of Nomdex
	Other string
	// Let it find a picture before it answers
	picture bool
}

func New(c config.Config, h *http.Client) Client {
	n := Client{Base: strings.TrimRight(cmp.Or(c.SearchURL, config.Nomdex), "/"), Key: c.SearchKey, HTTP: h}
	if !c.OnNomdex() {
		n.Other = config.ServiceName(c.SearchURL)
	}
	return n
}

func (c Client) Name() string { return cmp.Or(c.Other, "Nomdex") }

// BadID means it isn't an ID at all
type BadID struct{ error }

// Busy means the same request can work in a moment
type busy struct {
	error
	after time.Duration
}

func (c Client) get(ctx context.Context, path string, q url.Values, out any) error {
	return c.call(ctx, "GET", path+"?"+q.Encode(), nil, out)
}

func (c Client) call(ctx context.Context, method, path string, body []byte, out any) error {
	for start := time.Now(); ; {
		err := netx.Keep(ctx, c.Patience, func() error { return c.once(ctx, method, path, body, out) })
		var b busy
		if !errors.As(err, &b) || time.Since(start)+b.after > c.Patience || !netx.Sleep(ctx, b.after) {
			return err
		}
	}
}

func (c Client) once(ctx context.Context, method, path string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.Base+strings.TrimSuffix(path, "?"), bytes.NewReader(body))
	if err != nil {
		return netx.Scrub(err)
	}
	if c.Key != "" {
		req.Header.Set("Authorization", "Bearer "+c.Key)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if !c.picture {
		req.Header.Set("Prefer", "wait=0")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", netx.UserAgent())
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("can't reach %s: %w", c.Name(), netx.Scrub(err))
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusOK {
		err := json.NewDecoder(res.Body).Decode(out)
		if err != nil && !netx.Offline(err) {
			return fmt.Errorf("%s didn't answer like Nomdex does", c.Name())
		}
		return err
	}
	var e struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&e)
	switch code := res.StatusCode; {
	case e.Error.Code == "adult_hidden":
		return fmt.Errorf("%s hides it because it's adult", c.Name())
	case code == http.StatusNotFound, code == http.StatusGone:
		return fmt.Errorf("%w on %s", ErrNotFound, c.Name())
	case code == http.StatusUnauthorized && c.Key == "":
		return fmt.Errorf("%s needs a search_key", c.Name())
	case code == http.StatusUnauthorized:
		return fmt.Errorf("%s rejected search_key", c.Name())
	case code == http.StatusTooManyRequests:
		wait, _ := strconv.Atoi(res.Header.Get("Retry-After"))
		wait = max(wait, 1)
		return busy{fmt.Errorf("too many searches on %s, try again in %d seconds", c.Name(), wait), time.Duration(wait) * time.Second}
	case code >= 500:
		return busy{netx.Refuse(res), 5 * time.Second}
	case code == http.StatusBadRequest && e.Error.Message != "":
		err := fmt.Errorf("%s said: %s", c.Name(), tidy(e.Error.Message))
		if e.Error.Code == "invalid_id" {
			return BadID{err}
		}
		return err
	}
	return netx.Refuse(res)
}

// Keep text from a server on one line
func tidy(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// Server is what a search server says about itself
type Server struct {
	Object string   `json:"object"`
	Levels []string `json:"levels"`
	Types  []string `json:"types"`
	Key    string   `json:"key"`
}

// Server asks without sending the key
func (c Client) Server(ctx context.Context) (Server, error) {
	var s Server
	c.Key = ""
	err := c.get(ctx, "", nil, &s)
	if err == nil && s.Object != "server" || errors.Is(err, ErrNotFound) {
		err = fmt.Errorf("%s isn't Nomdex compatible", c.Name())
	}
	return s, err
}

// Ping checks the key
func (c Client) Ping(ctx context.Context) error {
	var r struct{}
	return c.get(ctx, "/search", url.Values{"q": {"a"}, "limit": {"1"}}, &r)
}

// Lists leave some of these out
type entry struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Kind     string `json:"kind"`
	Title    string `json:"title"`
	Year     int    `json:"year"`
	Released string `json:"release_date"`
	Seconds  int    `json:"duration_seconds"`
	Status   string `json:"status"`
	Season   *int   `json:"season_number"`
	Number   *int   `json:"episode_number"`
	PartOf   struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"part_of"`
	External map[string][]string `json:"external_ids"`
	Merged   []string            `json:"merged_ids"`
}

// A film is never a set of films, and a show is never one season or episode
func (e entry) what() (Kind, bool) {
	switch {
	case e.Type == "movie" && e.Kind != "series":
		return Movie, true
	case e.Type == "tv" && e.Kind == "series":
		return TV, true
	}
	return "", false
}

// IDs end up in file names, so check them
func (e entry) media() (Media, bool) {
	k, ok := e.what()
	m := Media{Kind: k, ID: strings.ToLower(e.ID), Title: e.Title, Ended: e.Status == "ended", Minutes: (e.Seconds + 30) / 60}
	if e.Year > 0 {
		m.Year = strconv.Itoa(e.Year)
	}
	if ids := e.External["imdb"]; len(ids) > 0 {
		m.IMDB = ids[0]
	}
	for _, id := range e.External["tmdb"] {
		if id, same := strings.CutPrefix(id, string(k)+":"); same {
			m.Old = append(m.Old, id)
		}
	}
	if len(m.Old) > 0 {
		m.TMDB, _ = strconv.Atoi(m.Old[0])
	}
	m.Old = append(m.Old, e.Merged...)
	return m, ok && IsID(m.ID)
}

// Say why something can't be downloaded
func (e entry) why() error {
	_, known := e.what()
	switch {
	case known:
		return errors.New("the search server gave something that isn't a Nomdex ID")
	case e.Type == "tv" && e.PartOf.ID != "":
		return fmt.Errorf("%s is part of %s, use the ID of the show, %s", tidy(e.Title), tidy(e.PartOf.Title), tidy(e.PartOf.ID))
	case e.Type == "movie" && e.Kind == "series":
		return fmt.Errorf("%s is a set of films, search for the one you want", tidy(e.Title))
	}
	return errors.New("only films and shows can be downloaded for now")
}

// Search by title, and by ID too if it could be one
func (c Client) Search(ctx context.Context, query string) ([]Media, error) {
	query = strings.TrimSpace(query)
	var ids []string
	n, _ := strconv.Atoi(query)
	sure := link.MatchString(query) || others.MatchString(query)
	switch {
	case number.MatchString(query):
		ids = []string{Ask(Movie, query), Ask(TV, query)}
	case sure, IsID(strings.ToLower(query)):
		ids = []string{query}
	}
	if len(ids) == 0 {
		return c.titles(ctx, query)
	}
	rs, err := c.lookup(ctx, ids)
	if err != nil {
		return nil, err
	}
	var out []Media
	for _, r := range rs {
		for _, e := range r.Matches {
			if m, ok := e.media(); ok {
				m.TMDB = n
				out = append(out, m)
			}
		}
	}
	if sure && len(out) > 0 {
		return out, nil
	}
	// 1917 could be a title too
	named, err := c.titles(ctx, query)
	for _, m := range named {
		if !slices.ContainsFunc(out, func(x Media) bool { return x.ID == m.ID }) {
			out = append(out, m)
		}
	}
	return out, err
}

func (c Client) titles(ctx context.Context, query string) ([]Media, error) {
	var r struct {
		Data []entry `json:"data"`
	}
	if err := c.get(ctx, "/search", url.Values{"q": {query}, "type": {"movie,tv"}}, &r); err != nil {
		return nil, err
	}
	var out []Media
	for _, e := range r.Data {
		if m, ok := e.media(); ok {
			out = append(out, m)
		}
	}
	return out, nil
}

type result struct {
	ID      string  `json:"id"`
	Matches []entry `json:"matches"`
}

// Most IDs a server has to take at once
const most = 10_000

func (c Client) lookup(ctx context.Context, ids []string) ([]result, error) {
	var out []result
	for some := range slices.Chunk(ids, most) {
		b, err := json.Marshal(map[string]any{"ids": some})
		if err != nil {
			return nil, err
		}
		var r struct {
			Data []result `json:"data"`
		}
		if err := c.call(ctx, "POST", "/lookup", b, &r); err != nil {
			return nil, err
		}
		if len(r.Data) != len(some) {
			return nil, fmt.Errorf("%s didn't answer like Nomdex does", c.Name())
		}
		out = append(out, r.Data...)
	}
	return out, nil
}

// Resolve turns any IDs into Nomdex ones, and keeps those it doesn't know
func (c Client) Resolve(ctx context.Context, ids []string) ([]string, error) {
	rs, err := c.lookup(ctx, ids)
	if err != nil {
		return nil, err
	}
	var out []string
	for i, r := range rs {
		if id := cmp.Or(r.ID, ids[i]); !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

func (c Client) entry(ctx context.Context, id string, out any) error {
	return c.get(ctx, "/entries/"+url.PathEscape(id), nil, out)
}

func (c Client) Get(ctx context.Context, id string) (Media, error) {
	var e entry
	if err := c.entry(ctx, id, &e); err != nil {
		return Media{}, err
	}
	m, ok := e.media()
	if !ok {
		return Media{}, e.why()
	}
	return m, nil
}

// Episodes lists every episode of a show
func (c Client) Episodes(ctx context.Context, id string) ([]Episode, error) {
	var out []Episode
	q := url.Values{"kind": {"episode"}, "limit": {"100"}}
	for {
		var r struct {
			Data []entry `json:"data"`
			Next string  `json:"next_cursor"`
		}
		if err := c.get(ctx, "/entries/"+url.PathEscape(id)+"/parts", q, &r); err != nil {
			return nil, err
		}
		for _, e := range r.Data {
			// Services need both numbers to find one
			if e.Season != nil && e.Number != nil {
				out = append(out, Episode{ID: e.ID, Season: *e.Season, Number: *e.Number, Name: e.Title, Year: e.Year, Aired: e.Released, Minutes: (e.Seconds + 30) / 60})
			}
		}
		if r.Next == "" || r.Next == q.Get("cursor") {
			return out, nil
		}
		q.Set("cursor", r.Next)
	}
}

// Fill adds what lists leave out of an episode
func (c Client) Fill(ctx context.Context, ep *Episode) error {
	var e entry
	if err := c.entry(ctx, ep.ID, &e); err != nil {
		return err
	}
	ep.Aired, ep.Minutes = e.Released, (e.Seconds+30)/60
	return nil
}

// Seasons gives each season there's an episode of, in order
func Seasons(eps []Episode) []int {
	var out []int
	for _, e := range eps {
		out = append(out, e.Season)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// Details is everything shown before a download
type Details struct {
	Media
	Poster   string // Full address
	Overview string
	Source   string // Has to be shown with the overview
	Genres   []string
	Released string
	Episodes int
	Makers   []Person
	Cast     []Person
}

type Person struct{ Name, Role string }

func (c Client) Details(ctx context.Context, id string) (Details, error) {
	var r struct {
		entry
		Image struct {
			URL string `json:"url"`
		} `json:"image"`
		About struct {
			Text   string `json:"text"`
			Source string `json:"source_url"`
		} `json:"description"`
		Genres   []string `json:"genres"`
		Episodes int      `json:"episode_count"`
		Credits  []struct {
			Who struct {
				Name string `json:"name"`
			} `json:"creator"`
			Role   string `json:"role"`
			Detail string `json:"detail"`
		} `json:"credits"`
	}
	c.picture = true
	if err := c.entry(ctx, id, &r); err != nil {
		return Details{}, err
	}
	m, ok := r.media()
	if !ok {
		return Details{}, r.why()
	}
	d := Details{Media: m, Overview: r.About.Text, Source: r.About.Source, Genres: r.Genres, Released: r.Released, Episodes: r.Episodes, Poster: r.Image.URL}
	if u, err := url.Parse(d.Poster); err == nil && d.Poster != "" {
		q := u.Query()
		q.Set("w", "384")
		u.RawQuery = q.Encode()
		d.Poster = u.String()
	}
	for _, role := range []string{"creator", "director", "writer"} {
		for _, p := range r.Credits {
			if p.Role != role {
				continue
			}
			if i := slices.IndexFunc(d.Makers, func(x Person) bool { return x.Name == p.Who.Name }); i >= 0 {
				if !strings.Contains(d.Makers[i].Role, role) {
					d.Makers[i].Role += ", " + role
				}
				continue
			}
			d.Makers = append(d.Makers, Person{p.Who.Name, role})
		}
	}
	for _, p := range r.Credits {
		if p.Role == "actor" || p.Role == "voice_actor" {
			d.Cast = append(d.Cast, Person{p.Who.Name, p.Detail})
		}
	}
	if m.Kind == TV {
		eps, err := c.Episodes(ctx, m.ID)
		if err != nil {
			return Details{}, err
		}
		d.Seasons = Seasons(eps)
	}
	return d, nil
}
