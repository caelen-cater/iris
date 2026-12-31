package tmdb

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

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
	ID      int
	Title   string
	Year    string
	IMDB    string
	Seasons []int
	Minutes int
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

var named = regexp.MustCompile(`^(.+) \((\d{4})\)$`)

type Episode struct {
	Season  int    `json:"season_number"`
	Number  int    `json:"episode_number"`
	Name    string `json:"name"`
	Aired   string `json:"air_date"`
	Minutes int    `json:"runtime"`
}

type Client struct {
	Base  string
	Token string
	HTTP  *http.Client
	// How long to retry while offline
	Patience time.Duration
	// Host of a server used instead of TMDB
	Other string
}

func New(c config.Config, h *http.Client) Client {
	t := Client{Base: strings.TrimRight(cmp.Or(c.SearchURL, config.TMDB), "/"), Token: c.SearchKey, HTTP: h}
	if !c.OnTMDB() {
		t.Other = config.ServiceName(c.SearchURL)
	}
	return t
}

func (c Client) Name() string {
	if c.Other != "" {
		return c.Other
	}
	return "TMDB"
}

func (c Client) get(ctx context.Context, path string, q url.Values, out any) error {
	return netx.Keep(ctx, c.Patience, func() error { return c.once(ctx, path, q, out) })
}

func (c Client) once(ctx context.Context, path string, q url.Values, out any) error {
	if q == nil {
		q = url.Values{}
	}
	// Use v4 tokens as bearer, v3 keys as a parameter
	bearer := strings.HasPrefix(c.Token, "eyJ")
	if !bearer && c.Token != "" {
		q.Set("api_key", c.Token)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", c.Base+path+"?"+q.Encode(), nil)
	if err != nil {
		return netx.Scrub(err)
	}
	if bearer {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req = req.WithContext(ctx)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", netx.UserAgent())
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("can't reach %s: %w", c.Name(), netx.Scrub(err))
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		return json.NewDecoder(res.Body).Decode(out)
	case http.StatusUnauthorized:
		return fmt.Errorf("%s rejected search_key", c.Name())
	case http.StatusNotFound:
		return fmt.Errorf("%w on %s", ErrNotFound, c.Name())
	}
	return netx.Refuse(res)
}

// Check the token
func (c Client) Ping(ctx context.Context) error {
	if c.Other != "" {
		_, err := c.Search(ctx, "a")
		return err
	}
	var r struct{}
	return c.get(ctx, "/configuration", nil, &r)
}

// Search by title, and by ID too if it's a number
func (c Client) Search(ctx context.Context, query string) ([]Media, error) {
	id, err := strconv.Atoi(query)
	if err != nil || id < 1 || strconv.Itoa(id) != query {
		return c.titles(ctx, query)
	}
	// Films and shows can share an ID, and 1917 could be a title
	var found [3][]Media
	var errs [3]error
	var wg sync.WaitGroup
	for i, kind := range []Kind{Movie, TV} {
		wg.Go(func() {
			m, err := c.Get(ctx, kind, id)
			if err == nil {
				found[i] = []Media{m}
			} else if !errors.Is(err, ErrNotFound) {
				errs[i] = err
			}
		})
	}
	wg.Go(func() { found[2], errs[2] = c.titles(ctx, query) })
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return append(slices.Concat(found[0], found[1]), slices.DeleteFunc(found[2], func(m Media) bool { return m.ID == id })...), nil
}

func (c Client) titles(ctx context.Context, query string) ([]Media, error) {
	var r struct {
		Results []struct {
			ID    int    `json:"id"`
			Type  string `json:"media_type"`
			Title string `json:"title"`
			Name  string `json:"name"`
			Date  string `json:"release_date"`
			Aired string `json:"first_air_date"`
		} `json:"results"`
	}
	if err := c.get(ctx, "/search/multi", url.Values{"query": {query}}, &r); err != nil {
		return nil, err
	}
	var out []Media
	for _, x := range r.Results {
		switch x.Type {
		case "movie":
			out = append(out, Media{Kind: Movie, ID: x.ID, Title: x.Title, Year: year(x.Date)})
		case "tv":
			out = append(out, Media{Kind: TV, ID: x.ID, Title: x.Name, Year: year(x.Aired)})
		}
	}
	return out, nil
}

// What films and shows have in common with their longer details
type details struct {
	Title   string `json:"title"`
	Name    string `json:"name"`
	Date    string `json:"release_date"`
	Aired   string `json:"first_air_date"`
	Runtime int    `json:"runtime"`
	Seasons []struct {
		Number int `json:"season_number"`
	} `json:"seasons"`
	External struct {
		IMDB string `json:"imdb_id"`
	} `json:"external_ids"`
}

func (r details) media(kind Kind, id int) Media {
	m := Media{Kind: kind, ID: id, IMDB: r.External.IMDB}
	if kind == Movie {
		m.Title, m.Year, m.Minutes = r.Title, year(r.Date), r.Runtime
		return m
	}
	m.Title, m.Year = r.Name, year(r.Aired)
	for _, s := range r.Seasons {
		m.Seasons = append(m.Seasons, s.Number)
	}
	return m
}

func (c Client) Get(ctx context.Context, kind Kind, id int) (Media, error) {
	var r details
	q := url.Values{"append_to_response": {"external_ids"}}
	if err := c.get(ctx, "/"+string(kind)+"/"+strconv.Itoa(id), q, &r); err != nil {
		return Media{Kind: kind, ID: id}, err
	}
	return r.media(kind, id), nil
}

// Details is everything shown before a download, empty where the server doesn't say
type Details struct {
	Media
	Poster   string // Full address
	Tagline  string
	Overview string
	Score    int // Out of 100, 0 for none
	Votes    int
	Genres   []string
	Rated    string // Like PG-13
	Released string
	Status   string
	Language string
	Episodes int
	Makers   []Person
	Cast     []Person
}

type Person struct{ Name, Role string }

const posters = "https://image.tmdb.org/t/p/w342"

func (c Client) Details(ctx context.Context, kind Kind, id int) (Details, error) {
	type name struct {
		Name string `json:"name"`
	}
	var r struct {
		details
		Poster   string  `json:"poster_path"`
		Tagline  string  `json:"tagline"`
		Overview string  `json:"overview"`
		Score    float64 `json:"vote_average"`
		Votes    int     `json:"vote_count"`
		Genres   []name  `json:"genres"`
		Status   string  `json:"status"`
		Language string  `json:"original_language"`
		Episodes int     `json:"number_of_episodes"`
		Creators []name  `json:"created_by"`
		Credits  struct {
			Cast []struct {
				Name string `json:"name"`
				Role string `json:"character"`
			} `json:"cast"`
			Crew []struct {
				Name string `json:"name"`
				Job  string `json:"job"`
			} `json:"crew"`
		} `json:"credits"`
		Releases struct {
			Results []struct {
				Country string `json:"iso_3166_1"`
				Dates   []struct {
					Rated string `json:"certification"`
				} `json:"release_dates"`
			} `json:"results"`
		} `json:"release_dates"`
		Ratings struct {
			Results []struct {
				Country string `json:"iso_3166_1"`
				Rated   string `json:"rating"`
			} `json:"results"`
		} `json:"content_ratings"`
	}
	extra := "external_ids,credits,release_dates"
	if kind == TV {
		extra = "external_ids,credits,content_ratings"
	}
	if err := c.get(ctx, "/"+string(kind)+"/"+strconv.Itoa(id), url.Values{"append_to_response": {extra}}, &r); err != nil {
		return Details{}, err
	}
	d := Details{
		Media: r.media(kind, id), Tagline: r.Tagline, Overview: r.Overview, Score: int(r.Score*10 + .5), Votes: r.Votes,
		Released: r.Date + r.Aired, Status: r.Status, Language: r.Language, Episodes: r.Episodes, Poster: r.Poster,
	}
	if strings.HasPrefix(r.Poster, "/") {
		d.Poster = posters + r.Poster
	}
	for _, g := range r.Genres {
		d.Genres = append(d.Genres, g.Name)
	}
	for _, p := range r.Creators {
		d.Makers = append(d.Makers, Person{p.Name, "Creator"})
	}
	for _, job := range []string{"Director", "Screenplay", "Writer", "Novel"} {
		for _, p := range r.Credits.Crew {
			if p.Job == job {
				d.Makers = append(d.Makers, Person{p.Name, job})
			}
		}
	}
	for _, p := range r.Credits.Cast {
		d.Cast = append(d.Cast, Person{p.Name, p.Role})
	}
	for _, x := range r.Releases.Results {
		for _, y := range x.Dates {
			if x.Country == "US" && d.Rated == "" {
				d.Rated = y.Rated
			}
		}
	}
	for _, x := range r.Ratings.Results {
		if x.Country == "US" {
			d.Rated = x.Rated
		}
	}
	return d, nil
}

func (c Client) Season(ctx context.Context, id, season int) ([]Episode, error) {
	var r struct {
		Episodes []Episode `json:"episodes"`
	}
	err := c.get(ctx, fmt.Sprintf("/tv/%d/season/%d", id, season), nil, &r)
	return r.Episodes, err
}

func year(date string) string {
	if len(date) < 4 {
		return ""
	}
	return date[:4]
}
