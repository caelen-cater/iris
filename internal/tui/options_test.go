package tui

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/job"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
	"github.com/caelen-cater/iris/internal/queue"
	"github.com/caelen-cater/iris/internal/show"
	"github.com/caelen-cater/iris/internal/worker"
)

// Act as a worker part way through these files of one queue item
func downloading(t *testing.T, m *model, it queue.Item, labels ...string) (queue.Worker, func(...string)) {
	t.Helper()
	if _, err := m.q.Add(it); err != nil {
		t.Fatal(err)
	}
	h, ok, err := m.q.Work()
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	t.Cleanup(h.Close)
	it, _, err = h.Next(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	all := map[string]worker.Active{}
	for _, l := range labels {
		base := l + " [fake0002]"
		p := filepath.Join(dir, base+".mkv")
		os.WriteFile(p, []byte("\x1a\x45\xdf\xa3 some video"), 0o644)
		os.WriteFile(filepath.Join(dir, "."+base+".json"), []byte(`{"size":4096,"ext":".mkv"}`), 0o644)
		all[l] = worker.Active{Item: it.ID, Label: l, Quality: "1080p", File: p, From: "addon.example", To: "/library/" + l, Status: job.Fetching, Done: 1024, Total: 4096}
		h.Keep(it.ID, queue.File{Label: l, Path: p, Quality: "1080p", From: "addon.example", To: "/library/" + l, Size: 4096})
	}
	state := func(labels ...string) {
		s := worker.State{At: time.Now()}
		for _, l := range labels {
			s.Active = append(s.Active, all[l])
		}
		b, _ := json.Marshal(s)
		p := filepath.Join(os.Getenv("HOME"), ".local", "state", "iris", "progress.json")
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		m.Update(tickMsg{})
	}
	state(labels...)
	return h, state
}

func TestChooseDownload(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	_, state := downloading(t, m, queue.Item{Kind: nomdex.TV, Media: fakenomdex.ID(2), Title: "Show (1990)"}, "Show S01E01 A", "Show S01E02 B", "Show S01E03 C")
	m.w, m.h = 120, 40
	at := func(label string) {
		t.Helper()
		for l := range strings.SplitSeq(m.render(), "\n") {
			if strings.Contains(l, "❯") && !strings.Contains(l, label) {
				t.Errorf("chose %q instead of %s", l, label)
			}
		}
		if !strings.Contains(m.render(), "❯") {
			t.Error("nothing is chosen")
		}
	}
	press(m, "down", "down", "down", "down")
	at("Settings")
	press(m, "down")
	at("S01E01")
	press(m, "down")
	at("S01E02")
	// Stay on the same one as others finish
	state("Show S01E02 B", "Show S01E03 C")
	at("S01E02")
	m.Update(newerMsg("2.1.0"))
	at("S01E02")
	press(m, "down", "down", "down")
	at("S01E03")
	press(m, "up")
	// And move to another once it's gone
	state("Show S01E03 C")
	at("S01E03")
	state()
	at("Update Iris")
	// Still there when there's no room for the bars
	state("Show S01E02 B", "Show S01E03 C")
	m.w, m.h = 60, 11
	press(m, "down")
	at("S01E02")
	press(m, "enter")
	if s := m.render(); !strings.Contains(s, "Show S01E02 B") || !strings.Contains(s, "Pause") {
		t.Error(s)
	}
	press(m, "esc")
	at("S01E02")
}

func TestDownloadOptions(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	var opened []string
	var env []string
	old := programs
	t.Cleanup(func() { programs = old })
	programs = opener{
		func(p string, e []string) error { opened, env = append(opened, "play "+p), e; return nil },
		func(p string, _ []string) error {
			opened = append(opened, "folder "+p)
			return errors.New("no file manager")
		},
	}
	t.Setenv("HTTPS_PROXY", "http://proxy.example")
	t.Setenv("MY_KEY", fakenomdex.Key)
	h, state := downloading(t, m, queue.Item{Kind: nomdex.TV, Media: fakenomdex.ID(2), Title: "Show (1990)", Seasons: "1"}, "Show S01E01 A", "Show S01E02 $(B)")
	m.w, m.h = 120, 40
	press(m, "down", "down", "down", "down", "down", "down", "enter")
	s := m.render()
	for _, want := range []string{"All of season 1, not just this episode", "Watch now", show.Title(), "Cancel", "Details", "Esc"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	press(m, "down", "enter", "down", "enter")
	if len(opened) != 2 || !strings.HasSuffix(opened[0], "Show S01E02 $(B) [fake0002].mkv") || !strings.HasPrefix(opened[1], "folder ") || !m.bad || !strings.Contains(m.note, "no file manager") {
		t.Errorf("%q %q", opened, m.note)
	}
	if slices.ContainsFunc(env, func(s string) bool {
		return strings.Contains(s, "proxy.example") || strings.Contains(s, fakenomdex.Key)
	}) {
		t.Error("gave the player a key or proxy")
	}
	press(m, "down", "down", "enter")
	s = m.render()
	for _, want := range []string{"1080p", "1.0KiB of 4.0KiB, 25%", "addon.example", "/library/Show S01E02", "Unfinished file", "Added"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	// Backing out of cancelling changes nothing
	press(m, "esc", "up", "enter")
	s = m.render()
	for _, want := range []string{"Cancel Show (1990)?", "Keep it", "Stops all of season 1, not just this episode, and deletes 2 unfinished files, 2.0KiB so far"} {
		if !strings.Contains(s, want) {
			t.Errorf("no %q in\n%s", want, s)
		}
	}
	press(m, "enter")
	if items, _ := m.q.Items(); len(items) != 1 || items[0].Paused || !strings.Contains(m.render(), "Watch now") {
		t.Errorf("%+v\n%s", items, m.render())
	}
	// Going back lands on the same download after another one finished
	state("Show S01E02 $(B)")
	press(m, "esc")
	if m.chosen() != "1 Show S01E02 $(B)" {
		t.Error(m.chosen())
	}

	go func() {
		for {
			if ids, err := h.Stopped([]int{1}); err != nil || len(ids) > 0 {
				state2, _ := json.Marshal(worker.State{At: time.Now()})
				os.WriteFile(filepath.Join(os.Getenv("HOME"), ".local", "state", "iris", "progress.json"), state2, 0o600)
				h.PutBack(1)
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}()
	press(m, "enter", "down", "down", "down", "enter", "down", "enter")
	if items, _ := m.q.Items(); len(items) != 0 || m.bad || m.note != "Cancelled Show (1990)" || len(m.pages) != 0 || m.at != home {
		t.Errorf("%+v %q", items, m.note)
	}
	if fs, _ := os.ReadDir(filepath.Dir(strings.TrimPrefix(opened[0], "play "))); len(fs) != 0 {
		t.Errorf("left %v", fs)
	}
}

func TestQueueOptions(t *testing.T) {
	m, url := newTest(t)
	setUp(t, m, url)
	var opened []string
	old := programs
	t.Cleanup(func() { programs = old })
	programs = opener{func(p string, _ []string) error { opened = append(opened, filepath.Base(p)); return nil }, nil}
	h, state := downloading(t, m, queue.Item{Kind: nomdex.TV, Media: fakenomdex.ID(2), Title: "Show (1990)"}, "Show S01E01 A", "Show S01E02 B")
	m.w, m.h = 120, 40
	press(m, "/queue", "enter", "down", "enter", "enter")
	h.PutBack(1)
	state()
	if items, _ := m.q.Items(); !items[0].Paused || m.chosen() != "1" {
		t.Errorf("%+v %q", items, m.chosen())
	}
	// Unfinished ones can still be watched while it's paused
	press(m, "enter")
	if s := m.render(); !strings.Contains(s, "Resume") || !strings.Contains(s, "All of Show (1990)") || strings.Contains(s, "not just") {
		t.Error(s)
	}
	press(m, "down", "enter", "down", "enter")
	if len(opened) != 1 || opened[0] != "Show S01E02 B [fake0002].mkv" {
		t.Errorf("%q %s", opened, m.note)
	}
	press(m, "esc", "down", "down", "down", "enter")
	if s := m.render(); !strings.Contains(s, "Paused") || !strings.Contains(s, "Show S01E01 A") {
		t.Error(s)
	}
	press(m, "down", "enter")
	if s := m.render(); !strings.Contains(s, "addon.example") || !strings.Contains(s, "/library/Show S01E01 A") {
		t.Error(s)
	}
	// Everything closes by itself if it goes away
	m.q.Remove(1)
	m.Update(tickMsg{})
	if s := m.render(); !strings.Contains(s, "isn't downloading any more") {
		t.Error(s)
	}
	press(m, "enter", "enter", "enter")
	if m.at != queued || len(m.pages) != 0 || !strings.Contains(m.render(), "Nothing in the queue") {
		t.Error(m.render())
	}
}
