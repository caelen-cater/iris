package tui

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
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
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
	"github.com/caelen-cater/iris/internal/poster"
	"github.com/caelen-cater/iris/internal/queue"
	"github.com/caelen-cater/iris/internal/remote/fakes3"
	"github.com/caelen-cater/iris/internal/worker"
)

const program = "#!/bin/sh\necho iris version 2.1.0\n"

func newTest(t *testing.T) (*model, string) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_STATE_HOME", "")
	video := binary.BigEndian.AppendUint32([]byte("\x00\x00\x00\x10ftypisom\x00\x00\x00\x00\x00\x00\x00\x08moov"), 1008)
	video = append(append(video, "mdat"...), make([]byte, 1000)...)
	film := fakenomdex.Film(1, "Film", "1960-01-01").With(fakenomdex.Entry{
		"duration_seconds": 96 * 60, "genres": []string{"horror"},
		"description": map[string]string{"text": strings.Repeat("Some people in a house. ", 12), "source_url": "https://en.wikipedia.org/wiki/Film"},
		"credits": []map[string]any{
			{"creator": map[string]string{"name": "A Director"}, "role": "director"},
			{"creator": map[string]string{"name": "An Actor"}, "role": "actor", "detail": "Ben"},
		},
	})
	found := fakenomdex.Handler(film, fakenomdex.Show(2, "Show on Film", fakenomdex.Episode(1, 1, "A", "1990-01-01"), fakenomdex.Episode(2, 1, "B", "1991-01-01")))
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasPrefix(p, "/v1"):
			found(w, r)
		case p == "/poster":
			png.Encode(w, image.NewRGBA(image.Rect(0, 0, 200, 300)))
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
	film["image"] = map[string]string{"url": s.URL + "/poster"}
	t.Cleanup(s.Close)
	ctx, cancel := context.WithCancel(context.Background())
	m, err := newModel(ctx, "2.0.0", func(c config.Config, on func(job.Event)) (*job.Runner, error) {
		r, err := job.New(c, on)
		if err == nil {
			r.Nomdex.Base = s.URL + "/v1"
		}
		return r, err
	})
	if err != nil {
		t.Fatal(err)
	}
	m.newDoctor = func(c config.Config) (*doctor.Doctor, error) {
		d, err := doctor.New(c)
		d.Search = s.URL + "/v1"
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
		case "up":
			_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyUp})
		case "down":
			_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyDown})
		case "right":
			_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
		case "left":
			_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
		case "esc":
			_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		default:
			for _, r := range k {
				m.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
			}
		}
		run(m, cmd)
	}
}

func run(m *model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range msg {
			run(m, c)
		}
	default:
		_, next := m.Update(msg)
		run(m, next)
	}
}

func setUp(t *testing.T, m *model, url string) {
	press(m, "enter", fakenomdex.Key, "enter", url+"/key=SECRETKEY/manifest.json", "enter")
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
	press(m, "enter", "ndx_HIDDEN")
	if strings.Contains(m.render(), "HIDDEN") {
		t.Error("key shown while typing")
	}
	press(m, "enter", "nonsense", "enter")
	if !m.bad || m.ask == nil {
		t.Error("bad URL accepted")
	}
	press(m, "esc", "enter", url+"/key=SECRETKEY", "enter")
	c, err := config.Load()
	if err != nil || len(c.Services) != 1 || c.Services[0].URL != url+"/key=SECRETKEY" {
		t.Errorf("%+v %v", c, err)
	}
	press(m, "/settings", "enter")
	if s := m.render(); strings.Contains(s, "SECRETKEY") || !strings.Contains(s, "127.0.0.1") {
		t.Error(s)
	}
	// Adding another keeps the first
	press(m, "down", "down", "enter", "down", "enter", "https://two.example/manifest.json", "enter")
	if len(m.cfg.Services) != 2 || m.cfg.Services[1].URL != "https://two.example/manifest.json" {
		t.Errorf("%q", m.cfg.Services)
	}
}

func TestSearchAndDownload(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	press(m, "film", "enter", "enter", "enter")
	press(m, "show", "enter", "down", "enter", "down", "enter", "3", "enter")
	if !m.bad {
		t.Error("season 3 doesn't exist")
	}
	press(m, "esc", "enter", "1", "enter", "down", "enter", "2-3", "enter")
	if s := m.render(); !strings.Contains(s, "Season 1, episode 2-3") {
		t.Error(s)
	}
	press(m, "up", "up", "enter")
	items, _ := m.q.Items()
	if len(items) != 2 || items[0].Media != fakenomdex.ID(1) || items[1].Seasons != "1" || items[1].Episodes != "2-3" {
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
	if _, err := os.Stat(filepath.Join(m.cfg.DownloadDir, "Movies", "Film (1960) [fake0001]", "Film (1960) [fake0001].mp4")); err != nil {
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
	m.found = []nomdex.Media{{Kind: nomdex.Movie, Title: strings.Repeat("x", 300)}}
	big := &sheet{Details: nomdex.Details{Media: nomdex.Media{Kind: nomdex.TV, Title: strings.Repeat("Name 日本 ", 40), Year: "1999", Seasons: []int{0, 1, 2}}, Poster: "x", Source: "https://en.wikipedia.org/wiki/" + strings.Repeat("x", 90),
		Overview: strings.Repeat("words 日本 ", 200), Genres: []string{strings.Repeat("genre ", 50)}, Makers: []nomdex.Person{{Name: strings.Repeat("maker ", 50)}},
		Cast: []nomdex.Person{{Name: strings.Repeat("cast ", 50)}}}, set: map[string]string{}, img: &poster.Picture{RGBA: image.NewRGBA(image.Rect(0, 0, 342, 513))}}
	m.up = true
	m.state = worker.State{Active: []worker.Active{
		{Item: 1, Label: strings.Repeat("Some Show S01E01 ", 9), Status: job.Fetching, Done: 5, Total: 10, Quality: "1080p", File: strings.Repeat("/folder", 60), To: strings.Repeat("/to", 90)},
		{Item: 1, Label: "b", Status: job.Waiting}, {Label: "c", Status: job.Starting},
	}}
	long := m.state.Active[0].Label
	for _, size := range [][2]int{{289, 80}, {120, 40}, {80, 24}, {60, 22}, {50, 15}, {30, 9}, {10, 3}} {
		m.w, m.h = size[0], size[1]
		check := func(name any) {
			out := m.render()
			if n := strings.Count(out, "\n") + 1; n > m.h {
				t.Errorf("%v screen %v is %d lines", size, name, n)
			}
			for _, l := range strings.Split(out, "\n") {
				if lipgloss.Width(l) > max(m.w, 26) {
					t.Errorf("%v screen %v has a line %d wide", size, name, lipgloss.Width(l))
				}
			}
		}
		for s := home; s <= details; s++ {
			m.at, m.cur, m.sheet = s, 20, big
			run(m, m.arrange())
			check(s)
		}
		m.open(home)
		for i := range m.rows() {
			m.cur = i
			check("home")
		}
		for _, label := range []string{"", long} {
			for name, rows := range map[string]func() []row{
				"options": func() []row { return m.optionRows(1, label) },
				"details": func() []row { return m.detailRows(1, label) },
			} {
				m.push(strings.Repeat("title ", 60), rows)
				for i := range rows() {
					m.cur = i
					check(name)
				}
				m.back()
			}
			m.askCancel("Cancel", 1, label)
			check("cancel")
			m.back()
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
	press(m, "film", "enter", "enter", "enter")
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
	press(m, "film", "enter", "enter", "enter")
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
	press(m, "film", "enter", "enter", "enter")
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

func TestDetailsPage(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	m.w, m.h = 110, 34
	press(m, "film", "enter", "enter")
	s := m.render()
	for _, want := range []string{"Film (1960)", "1960-01-01", "horror", "1h 36m", "Some people in a house", "From https://en.wikipedia.org/wiki/Film", "A Director (director)", "An Actor (Ben)", "Download", "Quality", "best", "Save to", m.cfg.DownloadDir, "48;2;0;0;0"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	if items, _ := m.q.Items(); len(items) != 0 {
		t.Error("started before asking")
	}
	// Change some things for this one
	press(m, "down", "right", "right", "down", "enter", "dv, hdr10", "enter", "down", "enter", "nonsense", "enter")
	if !m.bad || m.ask == nil {
		t.Error("took a codec that doesn't exist")
	}
	press(m, "esc")
	if s := m.render(); !strings.Contains(s, "1080p, only for this") || !strings.Contains(s, "dv, hdr10, only for this") {
		t.Error(s)
	}
	press(m, "up", "up", "up", "enter")
	items, _ := m.q.Items()
	if len(items) != 1 || items[0].Quality != "1080p" || len(items[0].Settings) != 1 || items[0].Settings["hdr"] != "dv, hdr10" {
		t.Fatalf("%+v", items)
	}
	if m.cfg.Quality != "best" || m.cfg.HDR != "" {
		t.Error("changed the normal settings")
	}
	press(m, "/queue", "enter")
	m.refresh()
	if s := m.render(); !strings.Contains(s, "1080p, hdr dv, hdr10") {
		t.Error(s)
	}
}

func TestPreview(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	m.w = 110
	press(m, "film", "enter", "enter")
	for range len(m.rows()) - 1 {
		press(m, "down")
	}
	press(m, "enter")
	if s := m.render(); !strings.Contains(s, "What you'd get") || !strings.Contains(s, "720p") || !strings.Contains(s, "Media/Movies/Film (1960) [fake0001]") {
		t.Errorf("%s\n%s", m.note, s)
	}
	if left, _ := os.ReadDir(m.cfg.DownloadDir); len(left) != 0 {
		t.Error("downloaded something")
	}
	press(m, "esc")
	if s := m.render(); !strings.Contains(s, "See what you'd get") || !strings.Contains(s, "1h 36m") {
		t.Error(s)
	}
	press(m, "esc")
	if m.at != results || m.cur != 0 {
		t.Error("should go back to the results")
	}
}

func TestHookScreens(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	press(m, "/hooks", "enter")
	if s := m.render(); !strings.Contains(s, "queue-finished") || !strings.Contains(s, "Added to the queue") {
		t.Error(s)
	}
	press(m, "enter", "enter", `echo "$IRIS_TITLE"`, "enter")
	c, err := config.Load()
	if err != nil || len(c.Hooks["added"]) != 1 || c.Hooks["added"][0] != `echo "$IRIS_TITLE"` {
		t.Fatalf("%q %v", c.Hooks, err)
	}
	press(m, "down", "down", "enter")
	if s := m.render(); !strings.Contains(s, "Worked") || !strings.Contains(s, "Example Show") {
		t.Error(s)
	}
	press(m, "esc", "up", "up", "enter", "; exit 3", "enter", "down", "down", "enter")
	if s := m.render(); !strings.Contains(s, "exit status 3") {
		t.Error(s)
	}
	// Changed by another program since it was opened
	press(m, "esc", "up", "up", "enter")
	c.Hooks["added"][0] = "true"
	c.Save()
	press(m, "x", "enter")
	if !m.bad {
		t.Error("overwrote a newer change")
	}
	press(m, "esc", "esc", "esc", "/hooks", "enter", "enter", "enter")
	m.in.SetValue("")
	press(m, "enter")
	if c, _ := config.Load(); len(c.Hooks) != 1 || m.at != settings {
		// It opened with the old command, so nothing should be removed
		t.Errorf("%q", c.Hooks)
	}
}

func TestServiceScreens(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	press(m, "/services", "enter", "down", "enter", "https://two.example/k=SECRETKEY/manifest.json", "enter")
	if s := m.render(); len(m.cfg.Services) != 2 || strings.Contains(s, "SECRETKEY") || !strings.Contains(s, "two.example") {
		t.Error(s)
	}
	// Adding one opens it
	press(m, "down", "enter")
	if s := m.render(); m.cfg.Services[1].For != "tv" || !regexp.MustCompile(`for movies\S*\s+\S*No`).MatchString(s) {
		t.Error(m.cfg.Services, s)
	}
	press(m, "down", "enter")
	if !m.bad || m.cfg.Services[1].For != "tv" {
		t.Errorf("used for nothing, %q", m.cfg.Services)
	}
	press(m, "up", "enter", "down", "down", "enter")
	if m.cfg.Services[0].URL != "https://two.example/k=SECRETKEY/manifest.json" || m.cfg.Services[0].For != "" {
		t.Errorf("didn't move, %q", m.cfg.Services)
	}
	press(m, "down", "enter")
	if c, _ := config.Load(); len(c.Services) != 1 || !strings.HasPrefix(c.Services[0].URL, url) {
		t.Errorf("removed the wrong one, %q", c.Services)
	}
}

func TestProfileScreens(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	press(m, "/profile", "enter", "down", "enter", "enter", "my laptop", "enter")
	if !m.bad {
		t.Error("took a name with a space")
	}
	m.in.SetValue("laptop")
	press(m, "enter", "down", "down", "down", "enter")
	m.in.SetValue("1080p")
	press(m, "enter")
	c, err := config.Load()
	if err != nil || c.Profiles["laptop"]["quality"] != "1080p" || len(c.Profiles["laptop"]) != 1 {
		t.Fatalf("%v %v", c.Profiles, err)
	}
	if s := m.render(); !strings.Contains(s, "Same as normal, ") {
		t.Error(s)
	}
	press(m, "enter")
	m.in.SetValue("-")
	press(m, "enter")
	if c, _ := config.Load(); len(c.Profiles["laptop"]) != 0 {
		t.Errorf("%v", c.Profiles)
	}
	press(m, "up", "up", "up", "enter")
	if m.using != "laptop" || m.at != home {
		t.Error("isn't using it")
	}
}

func TestMirrorScreens(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	s3, at := fakes3.New(t)
	add := func() {
		press(m, "enter", "b2", "enter", "down", "enter", at.Bucket, "enter", at.Endpoint, "enter", at.AccessKey, "enter", at.SecretKey, "enter", "films", "enter")
	}
	press(m, "/mirrors", "enter")
	s3.Look(func() { s3.Down = true })
	add()
	if len(m.cfg.Mirrors) != 0 || !strings.Contains(m.render(), "Add it anyway") {
		t.Fatal(m.note, m.render())
	}
	press(m, "enter")
	s3.Look(func() { s3.Down = false })
	add()
	c, err := config.Load()
	if err != nil || len(c.Mirrors) != 1 || c.Mirrors[0].Name != "b2" || c.Mirrors[0].Path != "films" {
		t.Fatalf("%+v %v\n%s", c.Mirrors, err, m.render())
	}
	if s := m.render(); !strings.Contains(s, "s3://"+at.Bucket+"/films") || strings.Contains(s, at.SecretKey) {
		t.Error(s)
	}
	press(m, "up", "enter", "enter")
	if m.bad || m.note == "" {
		t.Error(m.note)
	}
	for range len(m.rows()) {
		press(m, "down")
	}
	press(m, "enter")
	if c, _ := config.Load(); len(c.Mirrors) != 0 {
		t.Error("still there")
	}
}

func TestPosterInRealPictures(t *testing.T) {
	for way, want := range map[poster.Way]string{poster.Kitty: "a=T", poster.ITerm: "]1337;File="} {
		m, url := newTest(t)
		setUp(t, m, url)
		m.way = way
		m.w, m.h = 100, 30
		press(m, "film", "enter", "enter")
		m.sheet.cw = 0
		var sent []string
		var follow func(tea.Cmd)
		follow = func(c tea.Cmd) {
			if c == nil {
				return
			}
			switch msg := c().(type) {
			case tea.BatchMsg:
				for _, c := range msg {
					follow(c)
				}
			case tea.RawMsg:
				sent = append(sent, fmt.Sprint(msg.Msg))
			case paintMsg:
				_, next := m.Update(msg)
				follow(next)
			}
		}
		follow(m.arrange())
		if len(sent) != 1 || !strings.Contains(sent[0], want) {
			t.Errorf("sent %.80q", sent)
		}
		sent = nil
		_, cmd := m.Update(tickMsg{})
		if m.sheet.art == nil || cmd == nil {
			t.Error("took it away")
		}
		_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
		if m.sheet.art != nil || cmd == nil {
			t.Error("left the poster on the screen")
		}
	}
}

func TestLongDetails(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	why := strings.Repeat("a long reason ", 12) + "the end"
	rows := []row{{title: "One", detail: why, bad: true}, {title: "Two", detail: why}}
	for range 30 {
		rows = append(rows, row{title: "x"})
	}
	m.push("Test", func() []row { return rows })
	if s := m.render(); strings.Count(s, "the end") != 1 || !strings.Contains(s, " more") {
		t.Error(s)
	}
}

func TestSearchByID(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	press(m, " 2 ", "enter")
	if s := m.render(); !strings.Contains(s, "Show, TMDB ID 2") || strings.Count(s, "TMDB ID") != 1 {
		t.Error(s)
	}
	press(m, "enter")
	if m.at != details || m.sheet.ID != fakenomdex.ID(2) || m.sheet.Kind != nomdex.TV {
		t.Errorf("opened %+v", m.sheet)
	}
}
