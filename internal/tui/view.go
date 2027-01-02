package tui

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/caelen-cater/iris/internal/format"
	"github.com/caelen-cater/iris/internal/job"
	"github.com/caelen-cater/iris/internal/worker"
)

var logo = []string{
	"██            ██          ",
	"                          ",
	"██  ██▄████▄  ██  ▄██████▄",
	"██  ███▀  ▀▀  ██  ██▄▄▄▄  ",
	"██  ██        ██    ▀▀▀▀██",
	"██  ██        ██  ▀██████▀",
}

var (
	accent = lipgloss.Color("#A78BFA")
	shades = lipgloss.Blend1D(len(logo), lipgloss.Color("#C4B5FD"), lipgloss.Color("#8B5CF6"), lipgloss.Color("#4F46E5"))

	bold   = lipgloss.NewStyle().Bold(true)
	bright = lipgloss.NewStyle().Foreground(accent)
	strong = lipgloss.NewStyle().Foreground(accent).Bold(true)
	dim    = lipgloss.NewStyle().Foreground(lipgloss.Color("#7C8594"))
	good   = lipgloss.NewStyle().Foreground(lipgloss.Color("#34D399"))
	wrong  = lipgloss.NewStyle().Foreground(lipgloss.Color("#F87171"))
)

func (m *model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.WindowTitle = "Iris"
	return v
}

func (m *model) render() string {
	if m.w < 20 || m.h < 8 {
		return "Iris needs a bigger window"
	}
	top, bottom := m.header(), m.footer()
	live := m.downloads()
	if m.onSheet() {
		live = nil
	}
	room := m.h - len(top) - len(bottom) - len(live)
	// Hide progress before the menu on small screens
	if room < 3 {
		live, room = nil, m.h-len(top)-len(bottom)
	}
	rows := m.rows()
	// The ones with a progress bar can be chosen there instead
	if live != nil && m.onHome() {
		rows = m.menu()
	}
	body := append(m.list(rows, room), live...)
	for len(top)+len(body)+len(bottom) < m.h {
		body = append(body, "")
	}
	lines := append(append(top, body...), bottom...)
	cut := lipgloss.NewStyle().MaxWidth(m.w)
	for i, l := range lines {
		lines[i] = cut.Render(l)
	}
	return strings.Join(lines[:min(len(lines), m.h)], "\n")
}

// Start screen with nothing open over it
func (m *model) onHome() bool { return m.at == home && len(m.pages) == 0 && !m.typing() }

func (m *model) header() []string {
	version := m.version
	if m.using != "" {
		version += "  " + m.using + " profile"
	}
	name := bold.Render("Iris") + "  " + dim.Render(version)
	if m.h < 22 || m.w < 60 || m.onSheet() {
		return []string{" " + strong.Render("iris") + "  " + dim.Render(version) + "  " + m.status(), ""}
	}
	out := []string{""}
	for i, l := range logo {
		l = "  " + lipgloss.NewStyle().Foreground(shades[i]).Render(l) + "   "
		switch i {
		case len(logo) - 2:
			l += name
		case len(logo) - 1:
			l += m.status()
		}
		out = append(out, l)
	}
	return append(out, "")
}

func (m *model) status() string {
	switch {
	case len(m.cfg.Missing()) > 0:
		return dim.Render("● Not set up yet")
	case m.up && m.state.Problem != "":
		return wrong.Render("● " + m.state.Problem)
	case m.up && !m.mine:
		return good.Render("●") + dim.Render(" Background worker running")
	case len(m.state.Active) > 0:
		return good.Render("●") + dim.Render(" Downloading while Iris is open")
	case m.up:
		return good.Render("●") + dim.Render(" Ready")
	}
	return dim.Render("● Starting")
}

func (m *model) list(rows []row, room int) []string {
	if m.onSheet() {
		return m.page(room)
	}
	var out []string
	if t := m.title(); t != "" {
		out = append(out, "  "+dim.Render(t), "")
		room -= 2
	}
	if len(rows) == 0 {
		return append(out, "    "+dim.Render(m.empty()))
	}
	return append(out, m.table(rows, max(room-1, 1), m.w)...)
}

// Rows with the chosen one in view, and its details in full
func (m *model) table(rows []row, room, width int) (out []string) {
	wide := 0
	for _, r := range rows {
		wide = max(wide, lipgloss.Width(r.title))
	}
	wide = min(wide, width/2)
	var full []string
	if m.cur < len(rows) {
		full = strings.Split(lipgloss.NewStyle().Width(max(width-wide-9, 10)).Render(rows[m.cur].detail), "\n")
		full = full[:min(len(full), max(room/2, 1))]
	}
	fit := max(room-max(len(full)-1, 0), 1)
	from := max(0, min(m.cur-fit/2, len(rows)-fit))
	cut := lipgloss.NewStyle().MaxWidth(width)
	for i := from; i < min(from+fit, len(rows)); i++ {
		r := rows[i]
		mark, style, lines := "    ", lipgloss.NewStyle(), []string{r.detail}
		if i == m.cur && m.ask == nil {
			mark, style, lines = "  "+strong.Render("❯")+" ", strong, full
		}
		title := lipgloss.NewStyle().Width(wide).MaxWidth(wide).MaxHeight(1).Render(style.Render(r.title))
		look := dim
		if r.bad {
			look = wrong
		}
		out = append(out, cut.Render(mark+title+"   "+look.Render(strings.TrimRight(lines[0], " "))))
		for _, l := range lines[1:] {
			out = append(out, cut.Render(strings.Repeat(" ", wide+7)+look.Render(strings.TrimRight(l, " "))))
		}
	}
	if more := len(rows) - from - fit; more > 0 {
		out = append(out, "    "+dim.Render(fmt.Sprintf("↓ %d more", more)))
	}
	return out
}

func (m *model) downloads() []string {
	if !m.up || len(m.state.Active) == 0 {
		return nil
	}
	out := []string{""}
	first := len(m.menu())
	for i, a := range m.state.Active {
		mark, chosen := "    ", m.onHome() && m.ask == nil && m.cur == first+i
		if chosen {
			mark = "  " + strong.Render("❯") + " "
		}
		out = append(out, mark+m.progress(a, chosen))
		if a.Info != "" {
			out = append(out, "      "+dim.Render(a.Info))
		}
	}
	for _, a := range m.state.Active {
		if a.File != "" {
			out = append(out, "    "+dim.Render("Watch them early in "+filepath.Dir(a.File)))
			break
		}
	}
	return append(out, "")
}

func (m *model) progress(a worker.Active, chosen bool) string {
	const width = 24
	name := short(a.Label, min(40, m.w/3))
	if chosen {
		name = strong.Render(name)
	}
	name = lipgloss.NewStyle().Width(min(40, m.w/3)).MaxHeight(1).Render(name)
	text := m.doing(a)
	switch a.Status {
	case job.Starting:
		return name + "  " + dim.Render(text)
	case job.Waiting:
		return name + "  " + wrong.Render(short(text, max(m.w-min(40, m.w/3)-6, 5)))
	}
	bar := dim.Render(strings.Repeat("─", width))
	if a.Total > 0 {
		n := int(a.Done * width / a.Total)
		bar = bright.Render(strings.Repeat("━", n)) + dim.Render(strings.Repeat("─", width-n))
	}
	return name + "  " + bar + "  " + dim.Render(text)
}

// How a download is going, in words
func (m *model) doing(a worker.Active) string {
	switch a.Status {
	case job.Starting:
		return "Looking for it"
	case job.Waiting:
		return "Trying again, " + or(a.Note, "connection lost")
	}
	text := format.Size(a.Done)
	if a.Total > 0 {
		text = fmt.Sprintf("%3d%% of %s", a.Done*100/a.Total, format.Size(a.Total))
	}
	if s := m.speeds[a.Label].rate; s > 0 {
		text += "  " + format.Size(s) + "/s"
		if a.Total > a.Done {
			text += "  " + format.Span((a.Total-a.Done)/s) + " left"
		}
	}
	if a.Status == job.Uploading {
		text += "  to " + a.Mirror
	} else if a.Quality != "" {
		text += "  " + a.Quality
	}
	return text
}

func short(s string, n int) string {
	if lipgloss.Width(s) <= n {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && lipgloss.Width(string(r)) > n-1 {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

func (m *model) footer() []string {
	note := ""
	switch {
	case m.busy != "":
		note = "  " + bright.Render(m.busy)
	case m.note != "" && m.bad:
		note = "  " + wrong.Render(m.note)
	case m.note != "":
		note = "  " + good.Render(m.note)
	}
	out := []string{note}
	if m.ask != nil {
		out = append(out, "  "+strong.Render(m.ask.label))
	}
	m.in.SetWidth(max(m.w-9, 5))
	box := lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).BorderForeground(lipgloss.Color("#4B5563")).Width(m.w-2).Padding(0, 1)
	for _, l := range strings.Split(box.Render(bright.Render("› ")+m.in.View()), "\n") {
		out = append(out, " "+l)
	}
	keys := [][2]string{{"↑↓", "choose"}, {"Enter", "select"}, {"/", "commands"}, {"Ctrl+C", "leave"}}
	switch {
	case m.ask != nil:
		keys = [][2]string{{"Enter", "save"}, {"Esc", "cancel"}}
	case m.at != home || len(m.pages) > 0 || m.in.Value() != "":
		keys = [][2]string{{"↑↓", "choose"}, {"Enter", "select"}, {"Esc", "back"}, {"Ctrl+C", "leave"}}
	}
	if rows := m.rows(); m.ask == nil && m.in.Value() == "" && m.cur < len(rows) && rows[m.cur].turn != nil {
		keys = slices.Insert(keys, 1, [2]string{"←→", "change"})
	}
	hint := " "
	for _, k := range keys {
		hint += " " + bold.Render(k[0]) + " " + dim.Render(k[1]) + "  "
	}
	return append(out, hint)
}
