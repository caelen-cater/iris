package tui

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/doctor"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/job"
	"github.com/caelen-cater/iris/internal/queue"
	"github.com/caelen-cater/iris/internal/tmdb"
	"github.com/caelen-cater/iris/internal/worker"
)

const program = "#!/bin/sh\necho iris version 2.1.0\n"

func newTest(t *testing.T) (*model, string) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	video := binary.BigEndian.AppendUint32([]byte("\x00\x00\x00\x10ftypisom\x00\x00\x00\x00\x00\x00\x00\x08moov"), 1008)
	video = append(append(video, "mdat"...), make([]byte, 1000)...)
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case p == "/3/search/multi":
			w.Write([]byte(`{"results":[{"id":1,"media_type":"movie","title":"Film","release_date":"1960-01-01"},{"id":2,"media_type":"tv","name":"Show"}]}`))
		case p == "/3/movie/1":
			w.Write([]byte(`{"title":"Film","release_date":"1960-01-01","external_ids":{"imdb_id":"tt1"}}`))
		case p == "/3/tv/2":
			w.Write([]byte(`{"name":"Show","seasons":[{"season_number":1},{"season_number":2}],"external_ids":{"imdb_id":"tt2"}}`))
		case strings.HasSuffix(p, ".json"):
			w.Write([]byte(`{"streams":[{"name":"720p","url":"` + s.URL + `/file"}]}`))
		case strings.HasSuffix(p, "/releases/latest"):
			fmt.Fprintf(w, `{"tag_name":"v2.1.0","assets":[{"name":"iris-%s-%s","size":%d,"browser_download_url":"%[4]s/new"},{"name":"checksums.txt","browser_download_url":"%[4]s/sums"}]}`, runtime.GOOS, runtime.GOARCH, len(program), s.URL)
		case p == "/sums":
			fmt.Fprintf(w, "%x  iris-%s-%s\n", sha256.Sum256([]byte(program)), runtime.GOOS, runtime.GOARCH)
		case p == "/new":
			w.Write([]byte(program))
		case p == "/file":
			w.Header().Set("Content-Type", "video/mp4")
			w.Write(video)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	ctx, cancel := context.WithCancel(context.Background())
	m, err := newModel(ctx, "2.0.0", func(c config.Config, on func(job.Event)) (*job.Runner, error) {
		r, err := job.New(c, on)
		if err == nil {
			r.TMDB.Base = s.URL + "/3"
		}
		return r, err
	})
	if err != nil {
		t.Fatal(err)
	}
	m.newDoctor = func(c config.Config) (*doctor.Doctor, error) {
		d, err := doctor.New(c)
		d.TMDB, d.RD = s.URL+"/3", s.URL+"/rd"
		return d, err
	}
	m.updates.Base = s.URL
	m.updates.Exe = filepath.Join(t.TempDir(), "iris")
	t.Cleanup(func() { cancel(); m.wg.Wait() })
	return m, s.URL
}

// Type text and named keys, then run whatever they start
func press(m *model, keys ...string) {
	for _, k := range keys {
		var cmd tea.Cmd
		switch k {
		case "enter":
			_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
		case "down":
			_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		case "esc":
			_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		default:
			for _, r := range k {
				m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
			}
		}
		if cmd != nil {
			if msg := cmd(); msg != nil {
				m.Update(msg)
			}
		}
	}
}

func setUp(t *testing.T, m *model, url string) {
	press(m, "enter", "tok", "enter", url+"/key=SECRETKEY/manifest.json", "enter")
	if len(m.cfg.Missing()) != 0 {
		t.Fatalf("still missing %v, %s", m.cfg.Missing(), m.note)
	}
	if m.at != health {
		t.Error("setup should end with the checks")
	}
	press(m, "esc")
}

func TestFirstRun(t *testing.T) {
	m, url := newTest(t)
	if !strings.Contains(m.render(), "Not set up yet") {
		t.Error(m.render())
	}
	press(m, "enter", "HIDDEN")
	if strings.Contains(m.render(), "HIDDEN") {
		t.Error("key shown while typing")
	}
	press(m, "enter", "nonsense", "enter")
	if !m.bad || m.ask == nil {
		t.Error("bad URL accepted")
	}
	press(m, "esc", "enter", url+"/key=SECRETKEY", "enter")
	c, err := config.Load()
	if err != nil || len(c.Services) != 1 || c.Services[0] != url+"/key=SECRETKEY" {
		t.Errorf("%+v %v", c, err)
	}
	press(m, "/settings", "enter")
	if s := m.render(); strings.Contains(s, "SECRETKEY") || !strings.Contains(s, "127.0.0.1") {
		t.Error(s)
	}
	// Adding another keeps the first
	press(m, "down", "down", "enter", "https://two.example/manifest.json", "enter")
	if len(m.cfg.Services) != 2 || m.cfg.Services[1] != "https://two.example/manifest.json" {
		t.Errorf("%q", m.cfg.Services)
	}
}

func TestSearchAndDownload(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	press(m, "film", "enter", "enter")
	press(m, "show", "enter", "down", "enter", "3", "enter")
	if !m.bad {
		t.Error("season 3 doesn't exist")
	}
	press(m, "esc", "show", "enter", "down", "enter", "1", "enter", "2-3", "enter")
	items, _ := m.q.Items()
	if len(items) != 2 || items[0].TMDB != 1 || items[1].Seasons != "1" || items[1].Episodes != "2-3" {
		t.Fatalf("%+v", items)
	}
	m.q.Remove(items[1].ID)
	go m.work()()
	for range 300 {
		if items, _ := m.q.Items(); len(items) == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(m.cfg.DownloadDir, "Film (1960) [1].mp4")); err != nil {
		t.Error(err)
	}
	press(m, "/queue", "enter")
	m.refresh()
	if !strings.Contains(m.render(), "Nothing in the queue") {
		t.Error(m.render())
	}
}

func TestFitsAnyWindow(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	for i := range 40 {
		m.items = append(m.items, queue.Item{ID: i, Title: strings.Repeat("Long title 日本 ", 12), State: queue.Failed, Error: strings.Repeat("reason ", 30)})
	}
	m.found = []tmdb.Media{{Kind: tmdb.Movie, Title: strings.Repeat("x", 300)}}
	m.up = true
	m.state = worker.State{Active: []worker.Active{
		{Label: strings.Repeat("Some Show S01E01 ", 9), Status: job.Fetching, Done: 5, Total: 10, Quality: "1080p"},
		{Label: "b", Status: job.Waiting}, {Label: "c", Status: job.Starting},
	}}
	for _, size := range [][2]int{{289, 80}, {120, 40}, {80, 24}, {60, 22}, {50, 15}, {30, 9}, {10, 3}} {
		m.w, m.h = size[0], size[1]
		for s := home; s <= health; s++ {
			m.at, m.cur = s, 20
			out := m.render()
			if n := strings.Count(out, "\n") + 1; n > m.h {
				t.Errorf("%v screen %d is %d lines", size, s, n)
			}
			for _, l := range strings.Split(out, "\n") {
				if lipgloss.Width(l) > max(m.w, 26) {
					t.Errorf("%v screen %d has a line %d wide", size, s, lipgloss.Width(l))
				}
			}
		}
	}
}

func TestUpdate(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	if strings.Contains(m.render(), "Update Iris") {
		t.Error("offered before checking")
	}
	os.WriteFile(m.updates.Exe, []byte("old"), 0o755)
	m.Update(m.lookUp())
	if s := m.render(); !strings.Contains(s, "2.1.0 is out, you have 2.0.0") {
		t.Error(s)
	}
	press(m, "/update", "enter")
	b, _ := os.ReadFile(m.updates.Exe)
	if m.bad || string(b) != program || m.newer != "" || !strings.Contains(m.render(), "open Iris again") {
		t.Errorf("%s %q", m.note, b)
	}
}

func TestProfile(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	m.cfg.SetProfile("tv", "quality", "4k")
	press(m, "/profile", "enter")
	if s := m.render(); !strings.Contains(s, "quality=4k") {
		t.Error(s)
	}
	press(m, "down", "enter")
	if s := m.render(); !strings.Contains(s, "tv profile") {
		t.Error(s)
	}
	press(m, "film", "enter", "enter")
	if items, _ := m.q.Items(); len(items) != 1 || items[0].Profile != "tv" {
		t.Errorf("%+v", items)
	}
}

func TestHooks(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	log := filepath.Join(t.TempDir(), "log")
	m.cfg.Hooks = map[string][]string{"added": {"echo $IRIS_TITLE > " + log + "; exit 1"}}
	m.cfg.Save()
	m.hooks = hook.New(nil)
	press(m, "film", "enter", "enter")
	m.hooks.Wait()
	if b, _ := os.ReadFile(log); string(b) != "Film\n" {
		t.Errorf("%q", b)
	}
	m.refresh()
	if !m.bad || !strings.Contains(m.render(), "added hook failed") {
		t.Error(m.render())
	}
}

func TestPause(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	press(m, "film", "enter", "enter")
	press(m, "/pause", "enter")
	if s := m.render(); !strings.Contains(s, "Resume everything") || !strings.Contains(s, "Paused") {
		t.Error(s)
	}
	press(m, "enter")
	if held, _ := m.q.Paused(); held || !strings.Contains(m.render(), "Pause everything") {
		t.Error(m.render())
	}
	press(m, "down", "enter", "enter")
	if items, _ := m.q.Items(); !items[0].Paused {
		t.Errorf("%+v\n%s", items, m.render())
	}
	press(m, "esc", "/queue", "enter", "down", "enter")
	if s := m.render(); !strings.Contains(s, "Resume") || strings.Contains(s, "Try again") {
		t.Error(s)
	}
	press(m, "enter")
	if items, _ := m.q.Items(); items[0].Paused {
		t.Errorf("%+v", items)
	}
}

func TestCheckOneTitle(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	os.MkdirAll(m.cfg.DownloadDir, 0o755)
	for _, n := range []string{"One (1960) [1].mp4", "Two (1960) [2].mp4"} {
		os.WriteFile(filepath.Join(m.cfg.DownloadDir, n), []byte("not a video"), 0o644)
	}
	press(m, "/check two", "enter")
	if s := m.render(); !strings.Contains(s, "Two (1960)") || strings.Contains(s, "One (1960)") {
		t.Error(s)
	}
	press(m, "esc", "/check three", "enter")
	if !m.bad || !strings.Contains(m.render(), "three") {
		t.Error(m.render())
	}
}
