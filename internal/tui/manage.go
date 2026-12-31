package tui

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/caelen-cater/iris/internal/config"
)

// A list opened from another one
type page struct {
	title string
	rows  func() []row
	from  int // Where the cursor was before
}

type listMsg struct {
	title string
	rows  []row
}

func (m *model) push(title string, rows func() []row) tea.Cmd {
	m.pages = append(m.pages, page{title, rows, m.cur})
	m.cur = 0
	m.reset()
	return nil
}

func (m *model) back() tea.Cmd { return m.backTo(len(m.pages) - 1) }

func (m *model) backTo(n int) tea.Cmd {
	if n >= 0 && n < len(m.pages) {
		m.cur = m.pages[n].from
		m.pages = m.pages[:n]
	}
	m.reset()
	return nil
}

// Save a change, reloading first so ones made elsewhere aren't lost
func (m *model) change(note string, fn func(*config.Config) error) bool {
	c, err := config.Load()
	if err == nil {
		err = fn(&c)
	}
	if err == nil {
		err = c.Save()
	}
	if err != nil {
		m.fail(err)
		return false
	}
	m.cfg = c
	m.reset()
	m.say(note)
	return true
}

func (m *model) settingRows() []row {
	var out []row
	for _, f := range config.Fields {
		r := row{title: f.Key, detail: or(f.Show(m.cfg), "Not set"), act: func() tea.Cmd { m.edit(f, func() tea.Cmd { return nil }); return nil }}
		if f.Key == "services" {
			r.act = func() tea.Cmd { m.addService(func(string) tea.Cmd { return nil }); return nil }
		}
		out = append(out, r)
	}
	if len(m.cfg.Mirrors) == 0 {
		out = append(out, row{title: "mirrors", detail: "Send finished files somewhere else with: iris mirrors add <name>"})
	}
	return out
}

func (m *model) addService(next func(string) tea.Cmd) {
	m.prompt("Stremio add-on URL", "", false, func(v string) tea.Cmd {
		if v == "" {
			m.reset()
			return nil
		}
		ok := m.change("Added "+config.ServiceName(v), func(c *config.Config) error {
			if slices.Contains(c.Services, v) {
				return fmt.Errorf("%s is already added", config.ServiceName(v))
			}
			f, err := config.FindField("services")
			if err != nil {
				return err
			}
			n := len(c.Services)
			if err := f.Set(c, strings.Join(append(slices.Clone(c.Services), v), " ")); err != nil {
				return err
			}
			if len(c.Services) != n+1 {
				return errors.New("add one URL at a time")
			}
			return nil
		})
		if !ok {
			return nil
		}
		return next(v)
	})
}

// Switch profile
func (m *model) use(n string) func() tea.Cmd {
	return func() tea.Cmd {
		m.using = n
		m.say("Using " + or(n, "your normal settings") + " for what you add next")
		return m.open(home)
	}
}
