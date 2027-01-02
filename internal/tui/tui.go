package tui

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/doctor"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/job"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/poster"
	"github.com/caelen-cater/iris/internal/queue"
	"github.com/caelen-cater/iris/internal/service"
	"github.com/caelen-cater/iris/internal/update"
	"github.com/caelen-cater/iris/internal/worker"
)

type screen int

const (
	home screen = iota
	results
	queued
	item
	settings
	damaged
	health
	profile
	details
)

type row struct {
	title, detail string
	bad           bool
	act           func() tea.Cmd
	// Change it with the left and right keys
	turn func(by int)
}

type prompt struct {
	label string
	done  func(string) tea.Cmd
}

type speed struct {
	at   time.Time
	done int64
	rate int64
}

type model struct {
	ctx     context.Context
	version string
	w, h    int

	cfg       config.Config
	q         queue.Queue
	newRunner func(config.Config, func(job.Event)) (*job.Runner, error)
	newDoctor func(config.Config) (*doctor.Doctor, error)
	updates   update.Client
	newer     string
	using     string
	hooks     *hook.Runner
	// Last hook warning shown
	warned string

	at        screen
	cur       int
	in        textinput.Model
	ask       *prompt
	note      string
	bad       bool
	busy      string
	asked     string
	found     []nomdex.Media
	broken    []job.Damaged
	results   []doctor.Result
	picked    int
	sheet     *sheet
	pages     []page
	way       poster.Way
	few       bool // Only 256 colours
	items     []queue.Item
	held      bool // Whole queue is paused
	installed bool

	// Worker running inside this window, unless one is installed
	mine   bool
	stop   context.CancelFunc
	wg     sync.WaitGroup
	state  worker.State
	up     bool
	speeds map[string]speed
}

type (
	tickMsg   struct{}
	workerMsg struct{ err error }
	foundMsg  struct {
		asked string
		ms    []nomdex.Media
		err   error
	}
	brokenMsg struct {
		ds  []job.Damaged
		err error
	}
	healthMsg  []doctor.Result
	newerMsg   string
	updatedMsg struct {
		version string
		done    bool
		err     error
	}
	doneMsg struct {
		note string
		err  error
	}
)

func Run(ctx context.Context, version, profile string, hooks *hook.Runner) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m, err := newModel(ctx, version, job.New)
	if err != nil {
		return err
	}
	m.using, m.hooks = profile, hooks
	// Printing would break up the screen
	warn := hooks.Swap(nil)
	defer hooks.Swap(warn)
	_, err = tea.NewProgram(m, tea.WithContext(ctx)).Run()
	// Let running downloads save their place
	cancel()
	m.wg.Wait()
	if errors.Is(err, tea.ErrProgramKilled) || errors.Is(err, tea.ErrInterrupted) {
		return nil
	}
	return err
}

func newModel(ctx context.Context, version string, nr func(config.Config, func(job.Event)) (*job.Runner, error)) (*model, error) {
	c, err := config.Load()
	if err != nil {
		return nil, err
	}
	q, err := queue.Open()
	if err != nil {
		return nil, err
	}
	u, err := update.New(c.Proxy)
	if err != nil {
		return nil, err
	}
	in := textinput.New()
	in.Prompt = ""
	in.Focus()
	m := &model{ctx: ctx, version: version, cfg: c, q: q, newRunner: nr, newDoctor: doctor.New, updates: u, in: in, speeds: map[string]speed{}, way: poster.Detect(os.Getenv), w: 80, h: 24}
	m.reset()
	// Skip a warning from before this opened
	s, _ := worker.Current()
	m.warned = s.Warning
	m.refresh()
	return m, nil
}

func (m *model) Init() tea.Cmd { return tea.Batch(m.in.Focus(), tick(), m.work(), m.lookUp) }

func (m *model) lookUp() tea.Msg { return newerMsg(m.updates.Check(m.ctx, m.version)) }

func tick() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m *model) work() tea.Cmd {
	if service.Installed() || m.ctx.Err() != nil {
		return nil
	}
	ctx, stop := context.WithCancel(m.ctx)
	m.stop, m.mine = stop, true
	w := worker.New(m.q, m.cfg.Parallel)
	w.Runner = func(on func(job.Event)) (*job.Runner, error) {
		c, err := config.Load()
		if err != nil {
			return nil, err
		}
		return m.newRunner(c, on)
	}
	w.Hooks = m.hooks
	m.wg.Add(1)
	return func() tea.Msg {
		defer m.wg.Done()
		_, err := w.Run(ctx, false)
		return workerMsg{err}
	}
}

func (m *model) refresh() {
	if items, err := m.q.Items(); err == nil {
		m.items = items
	}
	if held, err := m.q.Paused(); err == nil {
		m.held = held
	}
	m.installed = service.Installed()
	m.state, m.up = worker.Current()
	for _, w := range []string{m.hooks.Warning(), m.state.Warning} {
		if w != "" && w != m.warned {
			m.warned = w
			m.fail(errors.New(w))
			break
		}
	}
	now := time.Now()
	seen := map[string]speed{}
	for _, a := range m.state.Active {
		s, ok := m.speeds[a.Label]
		if !ok || a.Done < s.done {
			s = speed{at: now, done: a.Done}
		} else if gap := now.Sub(s.at); gap > 1500*time.Millisecond {
			s = speed{now, a.Done, int64(float64(a.Done-s.done) / gap.Seconds())}
		}
		seen[a.Label] = s
	}
	m.speeds = seen
}

func (m *model) reset() {
	m.ask = nil
	m.in.Reset()
	m.in.EchoMode = textinput.EchoNormal
	m.in.Placeholder = "Search for a film or show, or type / for commands"
}

func (m *model) open(s screen) tea.Cmd {
	m.at, m.cur, m.pages = s, 0, nil
	m.reset()
	return nil
}

func (m *model) say(s string)   { m.note, m.bad = s, false }
func (m *model) fail(err error) { m.note, m.bad = err.Error(), true }

func (m *model) prompt(label, value string, secret bool, done func(string) tea.Cmd) {
	m.reset()
	m.ask = &prompt{label, done}
	m.in.Placeholder = ""
	m.in.SetValue(value)
	m.in.CursorEnd()
	if secret {
		m.in.EchoMode = textinput.EchoPassword
	}
}

func (m *model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	cmd := m.handle(msg)
	return m, tea.Batch(cmd, m.arrange())
}

func (m *model) handle(msg tea.Msg) tea.Cmd {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		// Everything gets drawn again, so the poster has to be too
		if m.sheet != nil && m.way == poster.ITerm {
			m.sheet.cw = 0
		}
		return nil
	case tea.ColorProfileMsg:
		m.few = msg.Profile < colorprofile.TrueColor
		return nil
	case tickMsg:
		m.refresh()
		m.cur = max(0, min(m.cur, len(m.rows())-1))
		return tick()
	case workerMsg:
		m.mine = false
		if m.ctx.Err() != nil {
			return nil
		}
		// Take over if the other worker goes away
		return tea.Tick(3*time.Second, func(time.Time) tea.Msg { return retryMsg{} })
	case retryMsg:
		if m.mine {
			return nil
		}
		return m.work()
	case foundMsg:
		m.busy = ""
		if msg.err != nil {
			m.fail(msg.err)
			return nil
		}
		m.asked, m.found = msg.asked, msg.ms
		return m.open(results)
	case detailsMsg:
		m.busy = ""
		if msg.err != nil {
			m.fail(msg.err)
			return nil
		}
		return m.show(msg.d)
	case posterMsg:
		if m.sheet != nil && m.sheet.Poster == msg.from {
			m.sheet.img, m.sheet.gone = msg.img, msg.img == nil
		}
		return nil
	case paintMsg:
		if m.onSheet() && m.sheet.cw == msg.cw && m.sheet.ch == msg.ch {
			return tea.Raw(poster.SendITerm(m.sheet.img, 2, 2, msg.cw, msg.ch))
		}
		return nil
	case listMsg:
		m.busy = ""
		return m.push(msg.title, func() []row { return msg.rows })
	case mirrorMsg:
		m.busy = ""
		return m.tried(msg)
	case brokenMsg:
		m.busy = ""
		if msg.err != nil {
			m.fail(msg.err)
			return nil
		}
		m.broken = msg.ds
		if len(msg.ds) == 0 {
			m.say("No damaged files")
			return nil
		}
		return m.open(damaged)
	case healthMsg:
		m.busy, m.results = "", msg
		return m.open(health)
	case newerMsg:
		m.newer = string(msg)
		return nil
	case updatedMsg:
		m.busy = ""
		switch {
		case msg.err != nil:
			m.fail(msg.err)
		case msg.done:
			m.newer = ""
			m.say("Updated to " + msg.version + ", open Iris again to use it")
		default:
			m.say(m.version + " is the latest version")
		}
		return nil
	case doneMsg:
		m.busy = ""
		m.refresh()
		if msg.err != nil {
			m.fail(msg.err)
		} else {
			m.say(msg.note)
		}
		return nil
	case tea.KeyPressMsg:
		return m.key(msg)
	}
	var cmd tea.Cmd
	m.in, cmd = m.in.Update(msg)
	return cmd
}

type retryMsg struct{}

func (m *model) key(k tea.KeyPressMsg) tea.Cmd {
	m.note = ""
	switch k.String() {
	case "ctrl+c":
		return tea.Quit
	case "esc":
		if m.ask != nil {
			m.reset()
			return nil
		}
		if m.in.Value() != "" {
			m.reset()
			m.cur = 0
			return nil
		}
		switch {
		case len(m.pages) > 0:
			return m.back()
		case m.at == item:
			return m.open(queued)
		case m.at == details:
			m.open(results)
			m.cur = max(slices.IndexFunc(m.found, func(x nomdex.Media) bool { return x.ID == m.sheet.ID }), 0)
			return nil
		}
		return m.open(home)
	case "up", "ctrl+p":
		m.cur = max(m.cur-1, 0)
		return nil
	case "down", "ctrl+n":
		m.cur = max(min(m.cur+1, len(m.rows())-1), 0)
		return nil
	case "left", "right":
		if rows := m.rows(); m.ask == nil && m.in.Value() == "" && m.cur < len(rows) && rows[m.cur].turn != nil {
			rows[m.cur].turn(map[string]int{"left": -1, "right": 1}[k.String()])
			return nil
		}
	case "tab":
		if rows := m.rows(); m.typing() && m.cur < len(rows) {
			m.in.SetValue(rows[m.cur].title)
			m.in.CursorEnd()
		}
		return nil
	case "enter":
		return m.enter()
	}
	before := m.in.Value()
	var cmd tea.Cmd
	m.in, cmd = m.in.Update(k)
	if m.ask == nil && m.in.Value() != before {
		m.cur = 0
	}
	return cmd
}

func (m *model) enter() tea.Cmd {
	v := strings.TrimSpace(m.in.Value())
	if m.ask != nil {
		return m.ask.done(v)
	}
	if v != "" && !m.typing() {
		return m.search(v)
	}
	rows := m.rows()
	if m.cur >= len(rows) || rows[m.cur].act == nil {
		return nil
	}
	if m.typing() {
		m.reset()
	}
	return rows[m.cur].act()
}

// Typing a command
func (m *model) typing() bool { return m.ask == nil && strings.HasPrefix(m.in.Value(), "/") }

const about = "Keys, quality, hooks, mirrors, folders and more"

func (m *model) commands() []row {
	command, title, _ := strings.Cut(m.in.Value(), " ")
	title = strings.TrimSpace(title)
	all := []row{
		{title: "/queue", detail: "See what's waiting", act: func() tea.Cmd { return m.open(queued) }},
		{title: "/pause", detail: "Pause the whole queue", act: func() tea.Cmd { return m.pauseAll(true) }},
		{title: "/resume", detail: "Carry on with the queue", act: func() tea.Cmd { return m.pauseAll(false) }},
		{title: "/missing", detail: "Fill gaps in the shows you have", act: m.fillGaps},
		{title: "/check", detail: "Look for damaged files, add a title to only check that", act: func() tea.Cmd { return m.check(title) }},
		{title: "/doctor", detail: "Test your settings, accounts and worker", act: m.checkUp},
		{title: "/worker", detail: "Turn the background worker on or off", act: m.toggleWorker},
		{title: "/profile", detail: "Switch between your saved sets of settings", act: func() tea.Cmd { return m.open(profile) }},
		{title: "/settings", detail: about, act: func() tea.Cmd { return m.open(settings) }},
		{title: "/services", detail: "Where Iris looks for media", act: m.under(m.services)},
		{title: "/hooks", detail: "Commands that run when something happens", act: m.under(m.hookEvents)},
		{title: "/mirrors", detail: "Where finished files are sent", act: m.under(m.mirrors)},
		{title: "/clips", detail: "Messages your service sent instead of a video", act: m.under(m.clips)},
		{title: "/update", detail: "Get the latest version of Iris", act: m.update},
		{title: "/home", detail: "Back to the start", act: func() tea.Cmd { return m.open(home) }},
		{title: "/quit", detail: "Leave Iris", act: func() tea.Cmd { return tea.Quit }},
	}
	return slices.DeleteFunc(all, func(r row) bool { return !strings.HasPrefix(r.title, command) || title != "" && r.title != "/check" })
}

func (m *model) title() string {
	if m.typing() {
		return ""
	}
	if n := len(m.pages); n > 0 {
		return m.pages[n-1].title
	}
	return map[screen]string{results: "Results", queued: "Queue", settings: "Settings", damaged: "Damaged files", health: "Checks", profile: "Profiles"}[m.at]
}

func (m *model) empty() string {
	switch {
	case m.typing():
		return "No command like that"
	case len(m.pages) > 0:
		return "Nothing here"
	case m.at == results:
		return "Nothing found"
	case m.at == queued:
		return "Nothing in the queue"
	}
	return ""
}

func (m *model) rows() []row {
	if m.typing() {
		return m.commands()
	}
	if n := len(m.pages); n > 0 {
		return m.pages[n-1].rows()
	}
	var out []row
	switch m.at {
	case details:
		return m.sheetRows()
	case home:
		if len(m.cfg.Missing()) > 0 {
			return []row{
				{title: "Set up Iris", detail: "A Nomdex key and a Stremio add-on", act: m.setUp},
				{title: "All settings", act: func() tea.Cmd { return m.open(settings) }},
			}
		}
		bg := "Off, downloads only run while Iris is open"
		if m.installed {
			bg = "On, downloads run on their own"
		}
		out = []row{
			{title: "Queue", detail: m.counts(), act: func() tea.Cmd { return m.open(queued) }},
			{title: "Fill missing episodes", detail: "For every show you have", act: m.fillGaps},
			{title: "Check for damaged files", detail: m.cfg.DownloadDir, act: func() tea.Cmd { return m.check("") }},
			{title: "Background worker", detail: bg, act: m.toggleWorker},
			{title: "Settings", detail: about, act: func() tea.Cmd { return m.open(settings) }},
		}
		if m.newer != "" {
			out = append(out, row{title: "Update Iris", detail: m.newer + " is out, you have " + m.version, act: m.update})
		}
	case results:
		for _, x := range m.found {
			kind := "Film"
			if x.Kind == nomdex.TV {
				kind = "Show"
			}
			if strconv.Itoa(x.TMDB) == m.asked {
				kind += ", TMDB ID " + m.asked
			}
			out = append(out, row{title: x.Name(), detail: kind, act: func() tea.Cmd { return m.choose(x) }})
		}
	case queued:
		if m.held {
			out = append(out, row{title: "Resume everything", detail: "The queue is paused", act: func() tea.Cmd { return m.pauseAll(false) }})
		} else if len(m.items) > 0 {
			out = append(out, row{title: "Pause everything", detail: m.counts(), act: func() tea.Cmd { return m.pauseAll(true) }})
		}
		for _, it := range m.items {
			it.State = it.Status(m.held)
			r := row{title: it.Title, detail: describe(it), bad: it.Error != "" && it.State != queue.Running && it.State != queue.Held}
			r.act = func() tea.Cmd {
				m.picked = it.ID
				return m.open(item)
			}
			out = append(out, r)
		}
	case item:
		i := slices.IndexFunc(m.items, func(it queue.Item) bool { return it.ID == m.picked })
		if i < 0 {
			return []row{{title: "Finished", detail: "Back to the queue", act: func() tea.Cmd { return m.open(queued) }}}
		}
		it := m.items[i]
		act := func(note string, fn func(int) error) func() tea.Cmd {
			return func() tea.Cmd {
				if err := fn(it.ID); err != nil {
					m.fail(err)
					return nil
				}
				m.say(note + " " + it.Title)
				m.refresh()
				return m.open(queued)
			}
		}
		hold := func(on bool) func(int) error {
			return func(id int) error {
				_, _, err := worker.Pause(m.q, m.hooks, id, on)
				return err
			}
		}
		first := row{title: "Pause", detail: it.Title, act: act("Paused", hold(true))}
		switch {
		case it.Paused && m.held:
			first = row{title: "Resume", detail: "The whole queue is paused too", act: act("Resumed", hold(false))}
		case it.Paused:
			first = row{title: "Resume", detail: it.Title, act: act("Resumed", hold(false))}
		case it.State == queue.Failed:
			first = row{title: "Try again now", detail: it.Title, act: act("Trying again:", m.q.Retry)}
		}
		out = []row{first}
		if it.State == queue.Waiting && !it.Paused && it.Error != "" {
			out = append(out, row{title: "Try again now", detail: it.Title, act: act("Trying again:", m.q.Retry)})
		}
		return append(out, []row{
			{title: "Remove", detail: "Files already downloaded stay", act: act("Removed", m.q.Remove)},
			{title: "Back", act: func() tea.Cmd { return m.open(queued) }},
		}...)
	case settings:
		return m.settingRows()
	case health:
		for _, r := range m.results {
			d := r.Detail
			if r.Fix != "" {
				d += ". Fix: " + r.Fix
			}
			out = append(out, row{title: r.Check, detail: d, bad: r.State == doctor.Fail})
		}
	case profile:
		out = append(out, row{title: "Normal", detail: "Your settings as they are", act: m.use("")})
		for _, n := range m.cfg.ProfileNames() {
			out = append(out, row{title: n, detail: m.cfg.Describe(n), act: m.use(n)})
		}
		out = append(out, row{title: "Make or change one", act: m.under(m.profiles)})
	case damaged:
		out = append(out, row{title: "Replace them all", detail: "Old files stay until the new ones are complete", act: func() tea.Cmd { return m.repair(m.broken) }})
		for _, d := range m.broken {
			out = append(out, row{title: filepath.Base(d.Path), detail: d.Why.Error(), bad: true, act: func() tea.Cmd { return m.repair([]job.Damaged{d}) }})
		}
	}
	return out
}

func (m *model) pauseAll(on bool) tea.Cmd {
	changed, err := worker.PauseAll(m.q, m.hooks, on)
	word := "resumed"
	if on {
		word = "paused"
	}
	switch {
	case err != nil:
		m.fail(err)
	case !changed && on:
		m.say("The queue is already paused")
	case !changed:
		m.say("The queue isn't paused")
	default:
		m.say("Queue " + word)
	}
	m.refresh()
	return m.open(queued)
}

func (m *model) counts() string {
	n := map[queue.State]int{}
	for _, it := range m.items {
		n[it.Status(m.held)]++
	}
	var out []string
	for _, s := range []struct {
		state queue.State
		word  string
	}{{queue.Running, "downloading"}, {queue.Waiting, "waiting"}, {queue.Held, "paused"}, {queue.Failed, "failed"}} {
		if n[s.state] > 0 {
			out = append(out, strconv.Itoa(n[s.state])+" "+s.word)
		}
	}
	if len(out) == 0 {
		return "Empty"
	}
	return strings.Join(out, ", ")
}

func describe(it queue.Item) string {
	d := map[queue.State]string{queue.Running: "Downloading", queue.Waiting: "Waiting", queue.Failed: "Failed", queue.Held: "Paused"}[it.State]
	if it.Profile != "" {
		d += ", " + it.Profile + " profile"
	}
	if it.Quality != "" {
		d += ", " + it.Quality
	}
	for _, k := range slices.Sorted(maps.Keys(it.Settings)) {
		d += ", " + strings.ToLower(names[k]) + " " + or(it.Settings[k], "any")
	}
	if it.Seasons != "" {
		d += ", season " + it.Seasons
	}
	if it.Episodes != "" {
		d += ", episode " + it.Episodes
	}
	if it.Error != "" && it.State != queue.Running {
		d += ", " + it.Error
		if it.State == queue.Waiting {
			d += ", next try " + it.RetryAt.Local().Format("15:04")
		}
	}
	return d
}

func (m *model) setUp() tea.Cmd {
	miss := m.cfg.Missing()
	if len(miss) == 0 {
		m.open(home)
		return m.checkUp()
	}
	f, err := config.FindField(miss[0])
	if err != nil {
		m.fail(err)
		return nil
	}
	if f.Key == "services" {
		m.addService(func(config.Service) tea.Cmd { return m.setUp() })
		return nil
	}
	m.edit(f, m.setUp)
	return nil
}

func (m *model) edit(f config.Field, next func() tea.Cmd) {
	label, value := f.Help, f.Get(m.cfg)
	if f.Secret && value != "" {
		label, value = f.Help+", Enter keeps it and - clears it", ""
	}
	m.prompt(label, value, f.Secret, func(v string) tea.Cmd {
		if f.Secret && v == "" {
			m.reset()
			return nil
		}
		if v == "-" {
			v = ""
		}
		key := m.cfg.SearchKey
		if !m.change("Saved "+f.Key, func(c *config.Config) error { return f.Set(c, v) }) {
			return nil
		}
		if f.Key == "search_url" && key != "" && m.cfg.SearchKey == "" {
			m.say("Saved search_url and removed search_key, because it was for the old server")
		}
		if f.Key == "parallel" && m.stop != nil {
			m.stop()
		}
		return next()
	})
}

func (m *model) runner() *job.Runner {
	c, err := m.cfg.With(m.using)
	if err != nil {
		m.fail(err)
		return nil
	}
	r, err := m.newRunner(c, nil)
	if err != nil {
		m.fail(err)
		return nil
	}
	r.Hooks = m.hooks
	r.Nomdex.Patience = 0
	return r
}

func (m *model) search(q string) tea.Cmd {
	r := m.runner()
	if r == nil {
		return nil
	}
	m.busy = "Searching"
	return func() tea.Msg {
		ms, err := r.Nomdex.Search(m.ctx, q)
		return foundMsg{q, ms, err}
	}
}

func (m *model) add(x nomdex.Media, it queue.Item) {
	if err := m.put(x, it); err != nil {
		m.fail(fmt.Errorf("%s is %w", x.Name(), err))
	} else {
		m.say("Added " + x.Name())
	}
	m.refresh()
	m.open(home)
}

func (m *model) put(x nomdex.Media, it queue.Item) error {
	it.Kind, it.Media, it.TMDB, it.Title = x.Kind, x.ID, x.TMDB, x.Name()
	_, err := m.q.Add(it)
	if err == nil {
		m.hooks.Fire(it.Hook(x))
	}
	return err
}

func (m *model) fillGaps() tea.Cmd {
	r := m.runner()
	if r == nil {
		return nil
	}
	m.busy = "Looking through your shows"
	return func() tea.Msg {
		ids, err := r.Shows(m.ctx)
		if err != nil {
			return doneMsg{err: err}
		}
		for _, id := range ids {
			x, err := r.Nomdex.Get(m.ctx, id)
			if err != nil {
				return doneMsg{err: err}
			}
			if err := m.put(x, queue.Item{Profile: m.using}); err != nil && !errors.Is(err, queue.ErrQueued) {
				return doneMsg{err: err}
			}
		}
		if len(ids) == 0 {
			return doneMsg{note: "No shows in your library yet"}
		}
		return doneMsg{note: fmt.Sprintf("Filling gaps in %d shows", len(ids))}
	}
}

func (m *model) checkUp() tea.Cmd {
	d, err := m.newDoctor(m.cfg)
	if err != nil {
		m.fail(err)
		return nil
	}
	m.busy = "Testing everything"
	return func() tea.Msg {
		var rs []doctor.Result
		d.Run(m.ctx, func(r doctor.Result) { rs = append(rs, r) })
		return healthMsg(rs)
	}
}

func (m *model) update() tea.Cmd {
	m.busy = "Updating Iris"
	return func() tea.Msg {
		v, done, err := m.updates.Update(m.ctx, m.version)
		return updatedMsg{v, done, err}
	}
}

func (m *model) check(title string) tea.Cmd {
	c, err := m.cfg.With(m.using)
	if err != nil {
		m.fail(err)
		return nil
	}
	m.busy = "Checking files"
	if title != "" {
		m.busy = "Checking " + title
	}
	return func() tea.Msg {
		ds, err := job.Check(c.DownloadDir, title)
		return brokenMsg{ds, err}
	}
}

func (m *model) repair(ds []job.Damaged) tea.Cmd {
	r := m.runner()
	if r == nil {
		return nil
	}
	m.busy = fmt.Sprintf("Replacing %d damaged", len(ds))
	m.open(home)
	return func() tea.Msg {
		var errs []error
		for _, d := range ds {
			if err := r.Repair(m.ctx, d); err != nil {
				errs = append(errs, err)
			}
		}
		if len(errs) > 0 {
			return doneMsg{err: fmt.Errorf("%d of %d couldn't be replaced: %w", len(errs), len(ds), errs[0])}
		}
		return doneMsg{note: fmt.Sprintf("Replaced %d", len(ds))}
	}
}

func (m *model) toggleWorker() tea.Cmd {
	if len(m.cfg.Missing()) > 0 {
		m.fail(errors.New("set up Iris first"))
		return nil
	}
	if m.installed {
		m.busy = "Turning the worker off"
		return func() tea.Msg {
			return doneMsg{"Background worker is off", service.Uninstall()}
		}
	}
	m.busy = "Turning the worker on"
	stop := m.stop
	return func() tea.Msg {
		// Hand the queue over
		if stop != nil {
			stop()
			m.wg.Wait()
		}
		return doneMsg{"Background worker is on", service.Install()}
	}
}
