package tui

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/doctor"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/notice"
	"github.com/caelen-cater/iris/internal/remote"
)

// A list opened from another one
type page struct {
	title string
	rows  func() []row
	// Where the cursor was before
	from int
	key  string
}

type (
	listMsg struct {
		title string
		rows  []row
	}
	mirrorMsg struct {
		cfg    config.Config
		result doctor.Result
		// Set if the server hasn't been seen before
		print string
	}
)

func (m *model) push(title string, rows func() []row) tea.Cmd {
	m.pages = append(m.pages, page{title, rows, m.cur, m.chosen()})
	m.cur = 0
	m.reset()
	return nil
}

func (m *model) back() tea.Cmd { return m.backTo(len(m.pages) - 1) }

func (m *model) backTo(n int) tea.Cmd {
	if n >= 0 && n < len(m.pages) {
		p := m.pages[n]
		m.cur, m.pages = p.from, m.pages[:n]
		m.reset()
		m.land(p.key)
		return nil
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

func (m *model) under(open func() tea.Cmd) func() tea.Cmd {
	return func() tea.Cmd {
		m.open(settings)
		return open()
	}
}

func (m *model) settingRows() []row {
	hooks := 0
	for _, cs := range m.cfg.Hooks {
		hooks += len(cs)
	}
	commands := "Run a command when something happens"
	if hooks > 0 {
		commands = strconv.Itoa(hooks) + " set up"
	}
	var mirrors []string
	for _, x := range m.cfg.Mirrors {
		mirrors = append(mirrors, x.Name)
	}
	var out []row
	for _, f := range config.Fields {
		r := row{title: f.Key, detail: or(f.Show(m.cfg), "Not set"), act: func() tea.Cmd { m.edit(f, func() tea.Cmd { return nil }); return nil }}
		switch f.Key {
		case "services":
			r.act = m.services
		case "download_dir":
			out = append(out,
				row{title: "hooks", detail: commands, act: m.hookEvents},
				row{title: "mirrors", detail: or(strings.Join(mirrors, ", "), "Send finished files somewhere else"), act: m.mirrors},
				row{title: "profiles", detail: or(strings.Join(m.cfg.ProfileNames(), ", "), "Save another set of settings"), act: m.profiles},
				row{title: "message clips", detail: "Messages your service sent instead of a video", act: m.clips},
			)
		}
		out = append(out, r)
	}
	if p, err := config.Path(); err == nil {
		out = append(out, row{title: "config file", detail: p})
	}
	return out
}

func (m *model) services() tea.Cmd {
	return m.push("Services, tried in order", func() []row {
		var out []row
		for i, s := range m.cfg.Services {
			d := strconv.Itoa(i + 1)
			if s.For != "" {
				d += ", only for " + s.What()
			}
			out = append(out, row{title: s.Name(), detail: d, act: func() tea.Cmd { return m.service(s.URL) }})
		}
		return append(out, row{title: "Add one", detail: "Any Stremio add-on", act: func() tea.Cmd {
			m.addService(func(s config.Service) tea.Cmd { return tea.Batch(m.service(s.URL), m.testService(s)) })
			return nil
		}})
	})
}

func (m *model) addService(next func(config.Service) tea.Cmd) {
	m.prompt("Stremio add-on URL", "", false, func(v string) tea.Cmd {
		if v == "" {
			m.reset()
			return nil
		}
		s := config.Service{URL: strings.TrimSpace(v)}
		if !m.change("Added "+s.Name(), func(c *config.Config) error { return c.AddService(s, false) }) {
			return nil
		}
		return next(s)
	})
}

func (m *model) testService(s config.Service) tea.Cmd {
	c := m.cfg
	c.Services = []config.Service{s}
	return m.test(s.Name(), c, func(d *doctor.Doctor) doctor.Result { return d.Service(m.ctx) })
}

func (m *model) test(name string, c config.Config, fn func(*doctor.Doctor) doctor.Result) tea.Cmd {
	d, err := m.newDoctor(c)
	if err != nil {
		m.fail(err)
		return nil
	}
	m.busy = "Testing " + name
	return func() tea.Msg {
		r := fn(d)
		if r.State == doctor.OK {
			return doneMsg{note: r.Detail}
		}
		return doneMsg{err: errors.New(r.Detail)}
	}
}

func (m *model) service(u string) tea.Cmd {
	name := config.Service{URL: u}.Name()
	change := func(said string, fn func(c *config.Config, i int) error) bool {
		return m.change(said, func(c *config.Config) error {
			i := c.Service(u)
			if i < 0 {
				return errors.New("it was removed somewhere else")
			}
			c.Services = slices.Clone(c.Services)
			return fn(c, i)
		})
	}
	move := func(by int) func() tea.Cmd {
		return func() tea.Cmd {
			change("Moved "+name, func(c *config.Config, i int) error {
				if i+by < 0 || i+by >= len(c.Services) {
					return errors.New("it was moved somewhere else")
				}
				c.Services[i], c.Services[i+by] = c.Services[i+by], c.Services[i]
				return nil
			})
			return nil
		}
	}
	return m.push(name, func() []row {
		i := m.cfg.Service(u)
		if i < 0 {
			return nil
		}
		s := m.cfg.Services[i]
		out := []row{{title: "Test it", act: func() tea.Cmd { return m.testService(s) }}}
		for _, t := range config.Types {
			d, said := "No", "Using "+name+" for "+t.Name
			if s.Has(t.Key) {
				d, said = "Yes", "Not using "+name+" for "+t.Name
			}
			out = append(out, row{title: "Look here for " + t.Name, detail: d, act: func() tea.Cmd {
				change(said, func(c *config.Config, i int) error { return c.Services[i].Toggle(t.Key) })
				return nil
			}})
		}
		if i > 0 {
			out = append(out, row{title: "Try it sooner", detail: "It's number " + strconv.Itoa(i+1), act: move(-1)})
		}
		if i < len(m.cfg.Services)-1 {
			out = append(out, row{title: "Try it later", detail: "It's number " + strconv.Itoa(i+1), act: move(1)})
		}
		return append(out, row{title: "Remove it", act: func() tea.Cmd {
			if change("Removed "+name, func(c *config.Config, i int) error {
				c.Services = slices.Delete(c.Services, i, i+1)
				return nil
			}) {
				return m.back()
			}
			return nil
		}})
	})
}

var when = map[string]string{
	"added": "Added to the queue", "started": "Download started", "ready": "Enough is downloaded to start watching",
	"finished": "Download finished and in your library", "failed": "Download failed", "paused": "Paused, stopped or lost connection",
	"resumed": "Carried on", "queue-finished": "Nothing left to download",
}

func (m *model) hookEvents() tea.Cmd {
	return m.push("Hooks", func() []row {
		var out []row
		for _, e := range config.HookEvents {
			out = append(out, row{title: e, detail: or(strings.Join(m.cfg.Hooks[e], "  and  "), when[e]), act: func() tea.Cmd { return m.hookEvent(e) }})
		}
		return out
	})
}

func (m *model) hookEvent(e string) tea.Cmd {
	return m.push("Hooks for "+e, func() []row {
		var out []row
		for i, command := range m.cfg.Hooks[e] {
			out = append(out, row{title: short(command, 60), detail: "Change or remove it", act: func() tea.Cmd { m.editHook(e, i, command); return nil }})
		}
		out = append(out, row{title: "Add a command", detail: when[e], act: func() tea.Cmd { m.editHook(e, -1, ""); return nil }})
		if len(m.cfg.Hooks[e]) > 0 {
			out = append(out, row{title: "Test", detail: "Runs them now with made up details", act: func() tea.Cmd { return m.testHooks(e) }})
		}
		return out
	})
}

// Change one command, or add it if i is -1
func (m *model) editHook(e string, i int, old string) {
	label, note := "Command to run, like echo \"$IRIS_TITLE\" >> ~/downloaded.txt", "Added"
	if i >= 0 {
		label, note = "Command to run, empty removes it", "Changed"
	}
	m.prompt(label, old, false, func(v string) tea.Cmd {
		if i < 0 && v == "" {
			m.reset()
			return nil
		}
		if v == "" {
			note = "Removed"
		}
		m.change(note+" "+e+" hook", func(c *config.Config) error {
			all := slices.Clone(c.Hooks[e])
			switch {
			case i < 0:
				all = append(all, v)
			case i >= len(all) || all[i] != old:
				return errors.New("this hook was changed somewhere else, open it again")
			case v == "":
				all = slices.Delete(all, i, i+1)
			default:
				all[i] = v
			}
			if c.Hooks == nil {
				c.Hooks = map[string][]string{}
			}
			c.Hooks[e] = all
			if len(all) == 0 {
				delete(c.Hooks, e)
			}
			return nil
		})
		return nil
	})
}

func (m *model) testHooks(e string) tea.Cmd {
	c := m.cfg
	m.busy = "Running " + e + " hooks"
	return func() tea.Msg {
		var out []row
		for _, command := range c.Hooks[e] {
			start := time.Now()
			text, err := hook.Run(c, command, hook.Example(c, e))
			r := row{title: short(command, 60), detail: "Worked, took " + time.Since(start).Round(time.Millisecond).String(), bad: err != nil}
			if err != nil {
				r.detail = err.Error()
			}
			out = append(out, r)
			for l := range strings.Lines(strings.TrimRight(text, "\n")) {
				out = append(out, row{title: "", detail: strings.TrimRight(l, "\n")})
			}
		}
		return listMsg{"What the " + e + " hooks did", out}
	}
}

func (m *model) mirrors() tea.Cmd {
	return m.push("Mirrors, where finished files are sent", func() []row {
		var out []row
		for _, x := range m.cfg.Mirrors {
			out = append(out, row{title: x.Name, detail: remote.Address(x, ""), act: func() tea.Cmd { return m.mirror(x.Name) }})
		}
		return append(out, row{title: "Add one", detail: "An SFTP server or S3 bucket, files are deleted here once they're there", act: m.addMirror})
	})
}

func (m *model) mirror(name string) tea.Cmd {
	return m.push(name, func() []row {
		i := slices.IndexFunc(m.cfg.Mirrors, func(x config.Mirror) bool { return x.Name == name })
		if i < 0 {
			return nil
		}
		x := m.cfg.Mirrors[i]
		out := []row{{title: "Test it", act: func() tea.Cmd {
			return m.test(name, m.cfg, func(d *doctor.Doctor) doctor.Result { return d.Mirror(m.ctx, x) })
		}}}
		for _, f := range x.Fields() {
			out = append(out, row{title: strings.TrimPrefix(f.Key, "mirrors."+name+"."), detail: or(f.Show(m.cfg), "Not set"),
				act: func() tea.Cmd { m.edit(f, func() tea.Cmd { return nil }); return nil }})
		}
		return append(out, row{title: "Remove it", detail: "Files already there stay", act: func() tea.Cmd {
			if m.change("Removed "+name, func(c *config.Config) error {
				c.Mirrors = slices.DeleteFunc(c.Mirrors, func(x config.Mirror) bool { return x.Name == name })
				return nil
			}) {
				return m.back()
			}
			return nil
		}})
	})
}

func (m *model) addMirror() tea.Cmd {
	m.prompt("Name for it, like nas", "", false, func(name string) tea.Cmd {
		// Find out about a bad name before asking anything else
		if err := (&config.Config{Mirrors: m.cfg.Mirrors}).AddMirror(config.Mirror{Name: name, Type: config.S3, Bucket: "x"}); err != nil {
			m.fail(err)
			return nil
		}
		start := func(x config.Mirror) func() tea.Cmd {
			return func() tea.Cmd {
				c := m.cfg
				c.Mirrors = append(slices.Clone(c.Mirrors), x)
				m.fill(c, x.Fields())
				return nil
			}
		}
		return m.push("What is "+name+"?", func() []row {
			return []row{
				{title: "SFTP server", detail: "Like a NAS or another computer", act: start(config.Mirror{Name: name, Type: config.SFTP, Port: 22})},
				{title: "S3 bucket", detail: "AWS, B2, R2 and others like them", act: start(config.Mirror{Name: name, Type: config.S3})},
			}
		})
	})
	return nil
}

// Ask for a new mirror's settings one by one, then try it
func (m *model) fill(c config.Config, fs []config.Field) {
	// These are worked out or almost never needed
	for len(fs) > 0 && (strings.HasSuffix(fs[0].Key, ".host_key") || strings.HasSuffix(fs[0].Key, ".region")) {
		fs = fs[1:]
	}
	f := fs[0]
	m.prompt(f.Help, "", f.Secret, func(v string) tea.Cmd {
		if err := f.Set(&c, or(v, f.Get(c))); err != nil {
			m.fail(err)
			return nil
		}
		if len(fs) > 1 {
			m.fill(c, fs[1:])
			return nil
		}
		m.reset()
		return m.tryMirror(c)
	})
}

func (m *model) tryMirror(c config.Config) tea.Cmd {
	x := c.Mirrors[len(c.Mirrors)-1]
	d, err := m.newDoctor(c)
	if err != nil {
		m.fail(err)
		return nil
	}
	m.busy = "Testing " + x.Name
	return func() tea.Msg {
		p, err := remote.Quick(x, c.Proxy)
		var u remote.UnknownHost
		if errors.As(err, &u) {
			return mirrorMsg{cfg: c, print: u.Fingerprint}
		}
		if p != nil {
			p.Close()
		}
		return mirrorMsg{cfg: c, result: d.Mirror(m.ctx, x)}
	}
}

func (m *model) tried(msg mirrorMsg) tea.Cmd {
	x := msg.cfg.Mirrors[len(msg.cfg.Mirrors)-1]
	list := slices.IndexFunc(m.pages, func(p page) bool { return strings.HasPrefix(p.title, "Mirrors") }) + 1
	add := func() tea.Cmd {
		if m.change("Added "+x.Name, func(c *config.Config) error { return c.AddMirror(x) }) {
			return m.backTo(list)
		}
		return nil
	}
	no := row{title: "Don't add it", act: func() tea.Cmd { return m.backTo(list) }}
	switch {
	case msg.print != "":
		return m.push("Is this its fingerprint?  "+msg.print, func() []row {
			return []row{{title: "Yes", act: func() tea.Cmd {
				m.back()
				c := msg.cfg
				c.Mirrors = slices.Clone(c.Mirrors)
				c.Mirrors[len(c.Mirrors)-1].HostKey = msg.print
				return m.tryMirror(c)
			}}, no}
		})
	case msg.result.State == doctor.Fail:
		return m.push(msg.result.Detail, func() []row { return []row{no, {title: "Add it anyway", act: add}} })
	}
	return add()
}

func (m *model) profiles() tea.Cmd {
	return m.push("Profiles", func() []row {
		var out []row
		for _, n := range m.cfg.ProfileNames() {
			out = append(out, row{title: n, detail: or(m.cfg.Describe(n), "Same as normal so far"), act: func() tea.Cmd { return m.editProfile(n) }})
		}
		return append(out, row{title: "Make one", detail: "Like laptop or tv, with its own quality and folder", act: func() tea.Cmd {
			m.prompt("Name for it, like laptop", "", false, func(n string) tea.Cmd {
				if !m.change("Made "+n, func(c *config.Config) error { return c.AddProfile(n) }) {
					return nil
				}
				return m.editProfile(n)
			})
			return nil
		}})
	})
}

func (m *model) editProfile(n string) tea.Cmd {
	return m.push(n+" profile", func() []row {
		if _, ok := m.cfg.Profiles[n]; !ok {
			return nil
		}
		c, err := m.cfg.With(n)
		if err != nil {
			return []row{{title: "Can't use it", detail: err.Error(), bad: true}}
		}
		out := []row{{title: "Use it", detail: "For what you add next", act: m.use(n)}}
		for _, f := range config.Fields {
			if !f.Profile {
				continue
			}
			_, own := m.cfg.Profiles[n][f.Key]
			d := or(f.Show(c), "Not set")
			if !own {
				d = "Same as normal, " + d
			}
			out = append(out, row{title: f.Key, detail: d, act: func() tea.Cmd {
				m.prompt(f.Help+", - for the same as normal", f.Get(c), false, func(v string) tea.Cmd {
					m.change("Saved "+f.Key+" for "+n, func(c *config.Config) error {
						if v == "-" {
							delete(c.Profiles[n], f.Key)
							return nil
						}
						return c.SetProfile(n, f.Key, v)
					})
					return nil
				})
				return nil
			}})
		}
		return append(out, row{title: "Remove it", act: func() tea.Cmd {
			if m.change("Removed "+n, func(c *config.Config) error { delete(c.Profiles, n); return nil }) {
				if m.using == n {
					m.using = ""
				}
				return m.back()
			}
			return nil
		}})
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

func (m *model) clips() tea.Cmd {
	means := map[notice.Kind]string{
		notice.Pending: "It's still downloading, check back", notice.Account: "There's a problem with your account, so stop",
		notice.Removed: "It was taken down, skip it", notice.Unknown: "Iris couldn't tell",
	}
	return m.push("Message clips", func() []row {
		ns, err := notice.List()
		if err != nil {
			return []row{{title: "Can't read them", detail: err.Error(), bad: true}}
		}
		var out []row
		for _, n := range ns {
			out = append(out, row{title: n.Hash[:12], detail: fmt.Sprintf("%s, %ds long, sent for %s", n.Kind, n.Seconds, n.For), act: func() tea.Cmd {
				return m.push("What does "+n.Hash[:12]+" mean?", func() []row {
					var out []row
					for _, k := range []notice.Kind{notice.Pending, notice.Account, notice.Removed} {
						out = append(out, row{title: string(k), detail: means[k], act: func() tea.Cmd {
							if _, err := notice.Set(n.Hash, k); err != nil {
								m.fail(err)
								return nil
							}
							m.say(n.Hash[:12] + " means " + string(k))
							return m.back()
						}})
					}
					return out
				})
			}})
		}
		if len(out) == 0 {
			out = []row{{title: "None yet", detail: "They show up here if your service sends one"}}
		}
		return out
	})
}
