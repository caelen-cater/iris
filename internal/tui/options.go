package tui

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/caelen-cater/iris/internal/download"
	"github.com/caelen-cater/iris/internal/format"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/job"
	"github.com/caelen-cater/iris/internal/library"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/queue"
	"github.com/caelen-cater/iris/internal/show"
	"github.com/caelen-cater/iris/internal/worker"
)

// One film or episode of a queue item that has started
type part struct {
	queue.File
	done int64
	// Nil if it isn't downloading right now
	live *worker.Active
}

// Opening other programs, swapped out by tests
type opener struct {
	play, folder func(path string, env []string) error
}

var programs = opener{show.Play, show.Folder}

func (m *model) item(id int) (queue.Item, bool) {
	i := slices.IndexFunc(m.items, func(it queue.Item) bool { return it.ID == id })
	if i < 0 {
		return queue.Item{}, false
	}
	return m.items[i], true
}

// Everything an item has started, or only the one with this label
func (m *model) parts(it queue.Item, label string) (out []part) {
	old := slices.Clone(it.Files)
	if m.up {
		for _, a := range m.state.Active {
			if a.Item != it.ID {
				continue
			}
			p := part{File: queue.File{Label: a.Label}, live: &a}
			if i := slices.IndexFunc(old, func(f queue.File) bool { return f.Label == a.Label }); i >= 0 {
				p.File = old[i]
				old = slices.Delete(old, i, i+1)
			}
			if a.File != "" {
				p.File, p.done = queue.File{Label: a.Label, Path: a.File, Quality: a.Quality, From: a.From, To: a.To, Size: max(a.Total, 0)}, a.Done
			} else {
				p.done = download.Have(p.Path)
			}
			out = append(out, p)
		}
	}
	for _, f := range old {
		if n := download.Have(f.Path); n > 0 {
			out = append(out, part{File: f, done: n})
		}
	}
	if label != "" {
		out = slices.DeleteFunc(out, func(p part) bool { return p.Label != label })
	}
	return out
}

func (p part) size() string {
	if p.Size > 0 {
		return fmt.Sprintf("%s of %s, %d%%", format.Size(p.done), format.Size(p.Size), p.done*100/p.Size)
	}
	return format.Size(p.done) + " so far"
}

// Say what else an item has, empty if it's only one film or episode
func others(it queue.Item) string {
	_, one := strconv.Atoi(it.Episodes)
	switch {
	case it.Kind == nomdex.Movie || one == nil:
		return ""
	case it.Episodes != "":
		return "episodes " + it.Episodes + " of season " + it.Seasons
	case it.Seasons != "":
		return "all of season " + it.Seasons
	}
	return "all of " + it.Title
}

func upper(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// Choose what to do with a download, or a whole queue item if there's no label
func (m *model) options(id int, label string) tea.Cmd {
	it, _ := m.item(id)
	return m.push(cmp.Or(label, it.Title), func() []row { return m.optionRows(id, label) })
}

func (m *model) gone() []row {
	return []row{{title: "Back", detail: "It isn't downloading any more", act: m.back}}
}

func (m *model) optionRows(id int, label string) []row {
	it, ok := m.item(id)
	ps := m.parts(it, label)
	if !ok || label != "" && len(ps) == 0 {
		return m.gone()
	}
	only := others(it)
	if only != "" && label != "" {
		only += ", not just this episode"
	}
	act := func(note string, fn func(int) error) func() tea.Cmd {
		return func() tea.Cmd {
			if err := fn(it.ID); err != nil {
				m.fail(err)
				return nil
			}
			m.say(note + " " + it.Title)
			m.back()
			m.keep(m.refresh)
			return nil
		}
	}
	hold := func(on bool) func(int) error {
		return func(id int) error {
			_, _, err := worker.Pause(m.q, m.hooks, id, on)
			return err
		}
	}
	again := row{title: "Try again now", detail: it.Error, act: act("Trying again:", m.q.Retry)}
	var out []row
	switch {
	case it.Paused && m.held:
		out = append(out, row{title: "Resume", detail: "The whole queue is paused too", act: act("Resumed", hold(false))})
	case it.Paused:
		out = append(out, row{title: "Resume", detail: or(upper(only), "Carries on from where it stopped"), act: act("Resumed", hold(false))})
	case it.State == queue.Failed:
		out = append(out, again)
	default:
		out = append(out, row{title: "Pause", detail: or(upper(only), "It can carry on from here later"), act: act("Paused", hold(true))})
		if it.State == queue.Waiting && it.Error != "" {
			out = append(out, again)
		}
	}
	files := slices.DeleteFunc(slices.Clone(ps), func(p part) bool { return p.Path == "" })
	if len(files) > 0 {
		play, folder := "Opens it in your video player", "Opens the folder it's in"
		if label == "" && only != "" {
			play, folder = "Opens "+files[0].Label+" in your video player", "Opens the folder "+files[0].Label+" is in"
		}
		if len(files) > 1 {
			play, folder = "Pick an episode to open in your video player", "Pick an episode to open its folder"
		}
		out = append(out,
			row{title: "Watch now", detail: play, act: m.pick("Watch now", it.ID, files, m.watch)},
			row{title: show.Title(), detail: folder, act: m.pick(show.Title(), it.ID, files, m.reveal)},
		)
	}
	word := "Cancel"
	if it.State == queue.Failed {
		word = "Remove"
	}
	return append(out,
		row{title: word, detail: m.loses(it, label), act: func() tea.Cmd { return m.askCancel(word, it.ID, label) }},
		row{title: "Details", detail: "Quality, size, where it's from and where it's going", act: func() tea.Cmd {
			return m.push(cmp.Or(label, it.Title), func() []row { return m.detailRows(id, label) })
		}},
	)
}

// Use the only file, or ask which one
func (m *model) pick(title string, id int, files []part, fn func(part) tea.Cmd) func() tea.Cmd {
	if len(files) == 1 {
		return func() tea.Cmd { return fn(files[0]) }
	}
	return func() tea.Cmd {
		return m.push(title, func() []row {
			it, _ := m.item(id)
			var out []row
			for _, p := range m.parts(it, "") {
				if p.Path != "" {
					out = append(out, row{title: p.Label, detail: p.size(), act: func() tea.Cmd { return fn(p) }})
				}
			}
			if len(out) == 0 {
				return m.gone()
			}
			return out
		})
	}
}

func (m *model) watch(p part) tea.Cmd {
	if _, err := os.Stat(p.Path); err == nil && !library.Playable(p.Path, p.done) {
		m.fail(errors.New("more of it has to download before it can play"))
		return nil
	}
	return m.launch(p, programs.play)
}

func (m *model) reveal(p part) tea.Cmd { return m.launch(p, programs.folder) }

func (m *model) launch(p part, open func(string, []string) error) tea.Cmd {
	if _, err := os.Stat(p.Path); err != nil {
		m.fail(errors.New("it isn't there any more"))
		return nil
	}
	env := hook.Clean(m.cfg)
	return func() tea.Msg { return doneMsg{"Opened " + p.Label, open(p.Path, env)} }
}

// What cancelling stops and deletes
func (m *model) loses(it queue.Item, label string) string {
	var size int64
	n := 0
	for _, p := range m.parts(it, "") {
		if p.Path != "" {
			n, size = n+1, size+p.done
		}
	}
	files := "takes it out of the queue"
	switch {
	case n == 1:
		files = "deletes the unfinished file, " + format.Size(size) + " so far"
	case n > 1:
		files = fmt.Sprintf("deletes %d unfinished files, %s so far", n, format.Size(size))
	}
	rest := others(it)
	if rest == "" {
		return upper(files)
	}
	if label != "" {
		rest += ", not just this episode,"
	}
	return "Stops " + rest + " and " + files + ". Finished episodes stay"
}

func (m *model) askCancel(word string, id int, label string) tea.Cmd {
	it, _ := m.item(id)
	return m.push(word+" "+it.Title+"?", func() []row {
		it, ok := m.item(id)
		if !ok {
			return m.gone()
		}
		return []row{
			{title: "Keep it", detail: "Go back without changing anything", act: m.back},
			{title: word + " it", detail: m.loses(it, label), act: func() tea.Cmd { return m.cancel(word, it) }},
		}
	})
}

func (m *model) cancel(word string, it queue.Item) tea.Cmd {
	m.backTo(0)
	doing, did := "Cancelling ", "Cancelled "
	if word == "Remove" {
		doing, did = "Removing ", "Removed "
	}
	m.busy = doing + it.Title
	// Closing Iris waits for this, so it always finishes
	done := make(chan error, 1)
	m.wg.Go(func() { done <- worker.Cancel(m.q, it.ID) })
	return func() tea.Msg { return doneMsg{did + it.Title, <-done} }
}

func (m *model) detailRows(id int, label string) []row {
	it, ok := m.item(id)
	ps := m.parts(it, label)
	if !ok || label != "" && len(ps) == 0 {
		return m.gone()
	}
	it.State = it.Status(m.held)
	added := row{title: "Added", detail: it.Added.Local().Format("2 January 2006, 15:04")}
	if label == "" && (len(ps) != 1 || others(it) != "") {
		out := []row{{title: "Status", detail: describe(it)}}
		for _, p := range ps {
			state := p.size()
			if p.live != nil {
				state = m.doing(*p.live)
			}
			out = append(out, row{title: p.Label, detail: state, act: func() tea.Cmd {
				return m.push(p.Label, func() []row { return m.detailRows(id, p.Label) })
			}})
		}
		return append(out, added)
	}
	p := ps[0]
	status := row{title: "Status", detail: describe(it)}
	if p.live != nil {
		status.detail, status.bad = m.doing(*p.live), p.live.Status == job.Waiting
	}
	out := []row{status}
	if p.Path != "" {
		out = append(out,
			row{title: "Quality", detail: or(p.Quality, "The service doesn't say")},
			row{title: "Size", detail: p.size()},
			row{title: "From", detail: p.From},
			row{title: "Going to", detail: p.To},
			row{title: "Unfinished file", detail: p.Path},
		)
	}
	if p.live != nil && p.live.Info != "" {
		out = append(out, row{title: "Notes", detail: p.live.Info})
	}
	return append(out, added)
}
