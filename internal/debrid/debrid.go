// Package debrid has Real-Debrid download torrents and gives a link to the file
package debrid

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/torrent"
)

const DefaultBase = "https://api.real-debrid.com/rest/1.0"

var (
	ErrPending = errors.New("Real-Debrid is still downloading it")
	ErrAccount = errors.New("Real-Debrid refused your key or subscription")
	errNobody  = errors.New("nobody is sharing it with Real-Debrid")
)

type Client struct {
	Base string
	Key  string
	HTTP *http.Client
	// Gap between checks, and how long to check before coming back later
	Gap, Wait time.Duration
	// How long it can sit there with nobody sharing it
	Alone time.Duration
}

func New(key string, h *http.Client) Client {
	return Client{Base: DefaultBase, Key: key, HTTP: h, Gap: time.Second, Wait: 15 * time.Second, Alone: 10 * time.Minute}
}

type file struct {
	ID       int    `json:"id"`
	Path     string `json:"path"`
	Bytes    int64  `json:"bytes"`
	Selected int    `json:"selected"`
}

type added struct {
	ID      string    `json:"id"`
	Hash    string    `json:"hash"`
	Status  string    `json:"status"`
	Added   time.Time `json:"added"`
	Seeders int       `json:"seeders"`
	Files   []file    `json:"files"`
	Links   []string  `json:"links"`
}

// Failed is an error code from Real-Debrid
type failed struct {
	Code int    `json:"error_code"`
	Why  string `json:"error"`
	http int
}

func (e failed) Error() string {
	switch e.Code {
	case 35:
		return "Real-Debrid won't download this one"
	case 0:
		return fmt.Sprintf("Real-Debrid returned %d", e.http)
	}
	return "Real-Debrid said " + strings.ReplaceAll(e.Why, "_", " ")
}

func (e failed) Unwrap() error {
	switch {
	case e.http == http.StatusUnauthorized, slices.Contains([]int{8, 9, 14, 15, 20}, e.Code):
		return ErrAccount
	// Too many at once, or too many requests
	case e.http == http.StatusTooManyRequests, e.Code == 21, e.Code == 34:
		return ErrPending
	}
	return nil
}

func (c Client) call(ctx context.Context, method, path string, form url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, strings.NewReader(form.Encode()))
	if err != nil {
		return netx.Scrub(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("User-Agent", netx.UserAgent())
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("can't reach Real-Debrid: %w", netx.Scrub(err))
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		e := failed{http: res.StatusCode}
		json.NewDecoder(res.Body).Decode(&e)
		return e
	}
	if out == nil || res.StatusCode == http.StatusNoContent {
		return nil
	}
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		return errors.New("Real-Debrid sent something unexpected")
	}
	return nil
}

func (c Client) info(ctx context.Context, id string) (a added, want []torrent.File, err error) {
	if err = c.call(ctx, "GET", "/torrents/info/"+url.PathEscape(id), nil, &a); err != nil {
		return a, nil, err
	}
	// Numbered from 1 in the same order as the torrent
	slices.SortFunc(a.Files, func(x, y file) int { return x.ID - y.ID })
	for _, f := range a.Files {
		want = append(want, torrent.File{Path: strings.TrimPrefix(f.Path, "/"), Size: f.Bytes})
	}
	return a, want, nil
}

// Link gets a direct link, or ErrPending if it isn't ready yet
func (c Client) Link(ctx context.Context, t torrent.Torrent) (string, error) {
	id, err := c.find(ctx, t)
	if err != nil {
		return "", err
	}
	if id == "" {
		var r struct {
			ID string `json:"id"`
		}
		if err := c.call(ctx, "POST", "/torrents/addMagnet", url.Values{"magnet": {t.Magnet()}}, &r); err != nil {
			return "", err
		}
		id = r.ID
	}
	for start := time.Now(); ; {
		a, files, err := c.info(ctx, id)
		if err != nil {
			return "", err
		}
		switch a.Status {
		case "waiting_files_selection":
			i, err := t.Pick(files)
			if err != nil {
				return "", err
			}
			if err := c.call(ctx, "POST", "/torrents/selectFiles/"+url.PathEscape(id), url.Values{"files": {strconv.Itoa(a.Files[i].ID)}}, nil); err != nil {
				return "", err
			}
		case "downloaded":
			return c.open(ctx, t, a, files)
		case "magnet_error", "error", "virus", "dead":
			return "", fmt.Errorf("Real-Debrid couldn't download it (%s)", strings.ReplaceAll(a.Status, "_", " "))
		case "magnet_conversion", "downloading":
			if a.Seeders == 0 && !a.Added.IsZero() && time.Since(a.Added) > c.Alone {
				return "", errNobody
			}
		}
		if time.Since(start) > c.Wait {
			return "", ErrPending
		}
		if !netx.Sleep(ctx, c.Gap) {
			return "", ctx.Err()
		}
	}
}

// Look for one that was already added with the right file picked
func (c Client) find(ctx context.Context, t torrent.Torrent) (string, error) {
	var all []added
	if err := c.call(ctx, "GET", "/torrents?limit=100", nil, &all); err != nil {
		return "", err
	}
	for _, x := range all {
		if !strings.EqualFold(x.Hash, t.Hash) {
			continue
		}
		a, files, err := c.info(ctx, x.ID)
		if err != nil {
			return "", err
		}
		if len(files) == 0 || a.Status == "waiting_files_selection" {
			return x.ID, nil
		}
		if i, err := t.Pick(files); err == nil && a.Files[i].Selected == 1 {
			return x.ID, nil
		}
	}
	return "", nil
}

func (c Client) open(ctx context.Context, t torrent.Torrent, a added, files []torrent.File) (string, error) {
	want, err := t.Pick(files)
	if err != nil {
		return "", err
	}
	// Links are only for the files that were picked, in order
	at, picked := -1, 0
	for i, f := range a.Files {
		if f.Selected != 1 {
			continue
		}
		if i == want {
			at = picked
		}
		picked++
	}
	if at < 0 || picked != len(a.Links) {
		return "", errors.New("Real-Debrid only has it as an archive")
	}
	var r struct {
		Link string `json:"download"`
	}
	if err := c.call(ctx, "POST", "/unrestrict/link", url.Values{"link": {a.Links[at]}}, &r); err != nil {
		return "", err
	}
	if !strings.HasPrefix(r.Link, "http") {
		return "", errors.New("Real-Debrid sent something unexpected")
	}
	return r.Link, nil
}
