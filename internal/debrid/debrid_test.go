package debrid

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/torrent"
)

const hash = "11ea02584fa6351956f35671962ab46354d99060"

// A Real-Debrid account in memory
type account struct {
	*httptest.Server
	list  []*added
	calls []string
	// Status after a file is picked
	then string
	fail string
}

func open(t *testing.T) (*account, Client) {
	a := &account{then: "downloaded"}
	files := []file{{3, "/Show/Show.S01E02.mkv", 9, 0}, {1, "/Show/a.txt", 1, 0}, {2, "/Show/Show.S01E01.mkv", 8, 0}}
	a.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		a.calls = append(a.calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer KEYKEYKEY" || r.UserAgent() != netx.UserAgent() {
			t.Errorf("sent %v", r.Header)
		}
		if a.fail != "" {
			w.WriteHeader(403)
			w.Write([]byte(a.fail))
			return
		}
		find := func() *added {
			for _, x := range a.list {
				if strings.HasSuffix(r.URL.Path, "/"+x.ID) {
					return x
				}
			}
			return &added{}
		}
		switch p := r.URL.Path; {
		case p == "/torrents":
			var out []added
			for _, x := range a.list {
				out = append(out, added{ID: x.ID, Hash: x.Hash, Status: x.Status})
			}
			json.NewEncoder(w).Encode(out)
		case p == "/torrents/addMagnet":
			m, ok := torrent.Magnet(r.Form.Get("magnet"))
			if !ok {
				t.Errorf("added %q", r.Form)
			}
			x := &added{ID: fmt.Sprint("ID", len(a.list)), Hash: strings.ToUpper(m.Hash), Status: "waiting_files_selection", Added: time.Now(), Files: append([]file{}, files...)}
			a.list = append(a.list, x)
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]string{"id": x.ID})
		case strings.HasPrefix(p, "/torrents/info/"):
			json.NewEncoder(w).Encode(find())
		case strings.HasPrefix(p, "/torrents/selectFiles/"):
			x := find()
			for i := range x.Files {
				if fmt.Sprint(x.Files[i].ID) == r.Form.Get("files") {
					x.Files[i].Selected = 1
				}
			}
			x.Status, x.Links = a.then, []string{"https://rd.example/d/" + r.Form.Get("files")}
			w.WriteHeader(204)
		case p == "/unrestrict/link":
			json.NewEncoder(w).Encode(map[string]string{"download": strings.Replace(r.Form.Get("link"), "/d/", "/file/", 1)})
		default:
			t.Error(p)
		}
	}))
	t.Cleanup(a.Close)
	return a, Client{Base: a.URL, Key: "KEYKEYKEY", HTTP: http.DefaultClient, Gap: time.Millisecond, Wait: 30 * time.Millisecond, Alone: time.Hour}
}

var second = torrent.Torrent{Hash: hash, Trackers: []string{"udp://a.example:1"}, Index: -1, Season: 1, Episode: 2}

func TestLink(t *testing.T) {
	a, c := open(t)
	got, err := c.Link(t.Context(), second)
	if err != nil || got != "https://rd.example/file/3" {
		t.Fatalf("%q %v", got, err)
	}
	// Ask again and it's already there
	a.calls = nil
	if got, err := c.Link(t.Context(), second); err != nil || got != "https://rd.example/file/3" || len(a.list) != 1 {
		t.Errorf("%q %v, added %d", got, err, len(a.list))
	}
	if s := strings.Join(a.calls, " "); strings.Contains(s, "addMagnet") || strings.Contains(s, "DELETE") {
		t.Error(s)
	}
	// A different episode of the same torrent needs its own
	first := second
	first.Episode = 1
	if got, err := c.Link(t.Context(), first); err != nil || got != "https://rd.example/file/2" || len(a.list) != 2 {
		t.Errorf("%q %v, added %d", got, err, len(a.list))
	}
}

func TestNotReady(t *testing.T) {
	a, c := open(t)
	a.then = "downloading"
	if _, err := c.Link(t.Context(), second); err != ErrPending {
		t.Error(err)
	}
	a.list[0].Status = "downloaded"
	if got, err := c.Link(t.Context(), second); err != nil || got == "" || len(a.list) != 1 {
		t.Errorf("%q %v", got, err)
	}
	a.list[0].Status, a.list[0].Added = "downloading", time.Now().Add(-2*time.Hour)
	if _, err := c.Link(t.Context(), second); err != errNobody {
		t.Error(err)
	}
	a.list[0].Seeders = 4
	if _, err := c.Link(t.Context(), second); err != ErrPending {
		t.Error(err)
	}
	for _, s := range []string{"magnet_error", "error", "virus", "dead"} {
		a.list[0].Status = s
		if _, err := c.Link(t.Context(), second); err == nil || errors.Is(err, ErrPending) || strings.Contains(err.Error(), "_") {
			t.Errorf("%s: %v", s, err)
		}
	}
	a.list[0].Status, a.list[0].Links = "downloaded", []string{"a", "b"}
	if _, err := c.Link(t.Context(), second); err == nil || !strings.Contains(err.Error(), "archive") {
		t.Error(err)
	}
	missing := second
	missing.Episode = 9
	if _, err := c.Link(t.Context(), missing); !errors.Is(err, torrent.ErrNoEpisode) {
		t.Error(err)
	}
}

func TestRefused(t *testing.T) {
	a, c := open(t)
	for body, want := range map[string]error{
		`{"error":"bad_token","error_code":8}`:          ErrAccount,
		`{"error":"permission_denied","error_code":20}`: ErrAccount,
		`{"error":"too_many_active","error_code":21}`:   ErrPending,
		`{"error":"too_many_requests","error_code":34}`: ErrPending,
		`{"error":"infringing_file","error_code":35}`:   nil,
		`<html>`: nil,
	} {
		a.fail = body
		_, err := c.Link(t.Context(), second)
		if err == nil || strings.Contains(err.Error(), "KEYKEYKEY") || (want != nil) != (errors.Is(err, ErrAccount) || errors.Is(err, ErrPending)) || want != nil && !errors.Is(err, want) {
			t.Errorf("%s: %v", body, err)
		}
	}
	c.Base = "http://127.0.0.1:1"
	if _, err := c.Link(t.Context(), second); err == nil || !netx.Offline(err) && !strings.Contains(err.Error(), "can't reach Real-Debrid") {
		t.Error(err)
	}
}
