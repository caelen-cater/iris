package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/format"
	"github.com/caelen-cater/iris/internal/job"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/poster"
	"github.com/caelen-cater/iris/internal/queue"
	"github.com/caelen-cater/iris/internal/tmdb"
)

// What's on the details page
type sheet struct {
	tmdb.Details
	it queue.Item
	// Changes only for this download
	set map[string]string
	img *poster.Picture
	// There's no poster to wait for
	gone bool
	// Picture in characters, and the size it was drawn at
	art    []string
	cw, ch int
}

type (
	detailsMsg struct {
		d   tmdb.Details
		err error
	}
	posterMsg struct {
		from string
		img  *poster.Picture
	}
	// Time to put the picture over the page
	paintMsg struct{ cw, ch int }
)

func (m *model) choose(x tmdb.Media) tea.Cmd {
	r := m.runner()
	if r == nil {
		return nil
	}
	m.busy = "Getting details"
	return func() tea.Msg {
		d, err := r.TMDB.Details(m.ctx, x.Kind, x.ID)
		return detailsMsg{d, err}
	}
}

func (m *model) show(d tmdb.Details) tea.Cmd {
	m.open(details)
	m.sheet = &sheet{Details: d, it: queue.Item{Profile: m.using}, set: map[string]string{}, gone: d.Poster == ""}
	r := m.runner()
	if r == nil || d.Poster == "" {
		return nil
	}
	return func() tea.Msg { return posterMsg{d.Poster, fetchPoster(m.ctx, r.Get.HTTP, d.Poster)} }
}

// A missing poster isn't worth an error
func fetchPoster(ctx context.Context, h *http.Client, from string) *poster.Picture {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", from, nil)
	if err != nil {
		return nil
	}
	req.Header.Set("User-Agent", netx.UserAgent())
	res, err := h.Do(req)
	if err != nil {
		return nil
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 10<<20))
	if err != nil || res.StatusCode != http.StatusOK {
		return nil
	}
	img, err := poster.Decode(b)
	if err != nil {
		return nil
	}
	return img
}

// Settings this download would use
func (m *model) effective() (config.Config, error) {
	c, err := m.cfg.With(m.sheet.it.Profile)
	if err != nil {
		return c, err
	}
	return c.Change(m.sheet.set)
}

var names = map[string]string{
	"quality": "Quality", "hdr": "HDR", "codecs": "Codecs", "audio_languages": "Audio", "subtitle_languages": "Subtitles",
	"priority": "Finish first", "download_dir": "Save to", "downloading_dir": "Unfinished files",
}

func (m *model) sheetRows() []row {
	s := m.sheet
	c, err := m.effective()
	if err != nil {
		return []row{{title: "Profile", detail: err.Error(), bad: true, act: m.pickProfile}}
	}
	what := "This film"
	if s.Kind == tmdb.TV {
		what = "All of it"
		if s.it.Seasons != "" {
			what = "Season " + s.it.Seasons
		}
		if s.it.Episodes != "" {
			what += ", episode " + s.it.Episodes
		}
	}
	out := []row{{title: "Download", detail: what, act: m.download}}
	if s.Kind == tmdb.TV {
		out = append(out, row{title: "Seasons", detail: or(s.it.Seasons, "All"), act: m.pickSeasons})
		if got, err := job.Select("season", s.it.Seasons, s.Seasons); s.it.Seasons != "" && err == nil && len(got) == 1 {
			out = append(out, row{title: "Episodes", detail: or(s.it.Episodes, "All"), act: m.pickEpisodes})
		}
	}
	for _, k := range []string{"quality", "hdr", "codecs", "audio_languages", "subtitle_languages", "priority", "download_dir", "downloading_dir"} {
		f, err := config.FindField(k)
		if err != nil || k == "priority" && s.Kind == tmdb.Movie {
			continue
		}
		v := f.Show(c)
		switch {
		case k == "priority" && v == "1":
			v = "1 episode"
		case k == "priority":
			v += " episodes"
		case v == "" && k == "downloading_dir":
			v = "Next to your library"
		case v == "":
			v = "Any"
		}
		if _, ok := s.set[k]; ok {
			v += ", only for this"
		}
		out = append(out, row{title: names[k], detail: v, act: func() tea.Cmd { return m.changeOne(f, f.Get(c)) }, turn: m.turner(f, f.Get(c))})
	}
	return append(out,
		row{title: "Profile", detail: or(s.it.Profile, "Normal"), act: m.pickProfile},
		row{title: "See what you'd get", detail: "Finds the files without downloading them", act: m.preview},
	)
}

func or(s, other string) string {
	if s == "" {
		return other
	}
	return s
}

// Common choices for the left and right keys
var turns = map[string][]string{
	"quality": {"best", "4k", "1080p", "720p", "480p"},
	"hdr":     {"", "yes", "no"},
}

func (m *model) turner(f config.Field, now string) func(int) {
	all := turns[f.Key]
	if all == nil {
		return nil
	}
	return func(by int) {
		i := slices.Index(all, now)
		if i < 0 {
			i = 0
		} else {
			i = (i + by + len(all)) % len(all)
		}
		m.setOne(f.Key, all[i])
	}
}

// Forget a change that's the same as the normal setting
func (m *model) setOne(key, v string) error {
	c, err := m.cfg.With(m.sheet.it.Profile)
	if err != nil {
		return err
	}
	f, err := config.FindField(key)
	if err != nil {
		return err
	}
	old := f.Get(c)
	if err := f.Set(&c, v); err != nil {
		return err
	}
	if f.Get(c) == old {
		delete(m.sheet.set, key)
	} else {
		m.sheet.set[key] = f.Get(c)
	}
	return nil
}

func (m *model) changeOne(f config.Field, now string) tea.Cmd {
	m.prompt(f.Help, now, false, func(v string) tea.Cmd {
		if err := m.setOne(f.Key, v); err != nil {
			m.fail(err)
			return nil
		}
		m.reset()
		return nil
	})
	return nil
}

func (m *model) pickSeasons() tea.Cmd {
	s := m.sheet
	last := 0
	for _, n := range s.Seasons {
		last = max(last, n)
	}
	m.prompt(fmt.Sprintf("Which seasons? 1 to %d, like 1 or 2-4, Enter for all", last), s.it.Seasons, false, func(v string) tea.Cmd {
		if _, err := job.Select("season", v, s.Seasons); err != nil {
			m.fail(err)
			return nil
		}
		if v != s.it.Seasons {
			s.it.Seasons, s.it.Episodes = v, ""
		}
		m.reset()
		return nil
	})
	return nil
}

func (m *model) pickEpisodes() tea.Cmd {
	m.prompt("Which episodes of season "+m.sheet.it.Seasons+"? Like 1 or 2-5, Enter for all", m.sheet.it.Episodes, false, func(v string) tea.Cmd {
		m.sheet.it.Episodes = v
		m.reset()
		return nil
	})
	return nil
}

func (m *model) pickProfile() tea.Cmd {
	return m.push("Profile for this download", func() []row {
		use := func(n string) func() tea.Cmd {
			return func() tea.Cmd {
				m.sheet.it.Profile = n
				return m.back()
			}
		}
		out := []row{{title: "Normal", detail: "Your settings as they are", act: use("")}}
		for _, n := range m.cfg.ProfileNames() {
			out = append(out, row{title: n, detail: m.cfg.Describe(n), act: use(n)})
		}
		return out
	})
}

// Queue item with everything picked on the page
func (s *sheet) item() queue.Item {
	it := s.it
	for k, v := range s.set {
		if k == "quality" {
			it.Quality = v
			continue
		}
		if it.Settings == nil {
			it.Settings = map[string]string{}
		}
		it.Settings[k] = v
	}
	return it
}

func (m *model) download() tea.Cmd {
	m.add(m.sheet.Media, m.sheet.item())
	return nil
}

func (m *model) preview() tea.Cmd {
	it := m.sheet.item()
	var rows []row
	r, err := m.newRunner(m.cfg, func(e job.Event) {
		switch e.Status {
		case job.Planned:
			d := e.Quality
			if e.Total > 0 {
				d = strings.TrimPrefix(d+", "+format.Size(e.Total), ", ")
			}
			rows = append(rows, row{title: e.Label, detail: d})
			for _, p := range e.Places {
				rows = append(rows, row{title: "  Goes in", detail: p[:max(0, strings.LastIndexAny(p, `/\`))]})
			}
		case job.Skipped:
			rows = append(rows, row{title: e.Label, detail: "You already have it, " + e.Note})
		case job.Broken:
			rows = append(rows, row{title: e.Label, detail: e.Note, bad: true})
		}
	})
	if err != nil {
		m.fail(err)
		return nil
	}
	r.TMDB.Patience, r.Source.Patience = 0, 0
	q := job.Request{Kind: m.sheet.Kind, ID: m.sheet.ID, Seasons: it.Seasons, Episodes: it.Episodes, Quality: it.Quality,
		Profile: it.Profile, Settings: it.Settings, DryRun: true}
	m.busy = "Looking for it"
	return func() tea.Msg {
		err := r.Run(m.ctx, q)
		var f job.Failures
		if err != nil && !errors.As(err, &f) {
			return doneMsg{err: err}
		}
		return listMsg{"What you'd get", rows}
	}
}

// Size of the poster on this window
func (m *model) space() (cols, rows int) {
	if m.sheet == nil || m.sheet.Poster == "" || m.w < 60 {
		return 0, 0
	}
	// Leave out the lines at the top and bottom
	room := m.h - 8
	return min(m.w*2/5, 46), min(room, 32)
}

// Is the details page on screen
func (m *model) onSheet() bool {
	return m.at == details && len(m.pages) == 0 && !m.typing()
}

// Draw the poster again if the window changed, or take it away
func (m *model) arrange() tea.Cmd {
	s := m.sheet
	if !m.onSheet() {
		return m.wipe()
	}
	if s.img == nil {
		return nil
	}
	cols, rows := m.space()
	if cols < 8 || rows < 6 {
		return m.wipe()
	}
	cw, ch := poster.Fit(s.img, cols, rows)
	if cw == s.cw && ch == s.ch {
		return nil
	}
	s.cw, s.ch = cw, ch
	switch m.way {
	case poster.Kitty:
		s.art = poster.Spaces(cw, ch)
		return tea.Raw(poster.SendKitty(s.img, cw, ch))
	case poster.ITerm:
		s.art = make([]string, ch)
		return m.paint()
	}
	s.art = poster.Draw(s.img, cw, ch, m.few)
	return nil
}

// Let the page draw first
func (m *model) paint() tea.Cmd {
	cw, ch := m.sheet.cw, m.sheet.ch
	return tea.Tick(80*time.Millisecond, func(time.Time) tea.Msg { return paintMsg{cw, ch} })
}

// Take the poster off the screen
func (m *model) wipe() tea.Cmd {
	s := m.sheet
	if s == nil || s.art == nil {
		return nil
	}
	s.art, s.cw, s.ch = nil, 0, 0
	switch m.way {
	case poster.Kitty:
		return tea.Raw(poster.ForgetKitty())
	case poster.ITerm:
		return tea.ClearScreen
	}
	return nil
}

// The page, with the poster on the left if there's room
func (m *model) page(room int) []string {
	s := m.sheet
	gap := 0
	if cols, rows := m.space(); cols >= 8 && rows >= 6 {
		gap = s.cw
		// Save room while it loads
		if s.img == nil && !s.gone {
			gap = min(cols, rows*4/3)
		}
	}
	if gap > 0 {
		gap += 3
	}
	wide := max(m.w-gap-4, 10)
	rows := m.rows()
	// Always leave room for a few choices
	least := min(len(rows), max(room/3, 4))
	text := s.text(wide, room-least-2)
	side := append(text, "")
	side = append(side, m.table(rows, max(room-len(side)-1, 1), wide+2)...)
	for len(side) < min(len(s.art), room) {
		side = append(side, "")
	}
	pad := strings.Repeat(" ", gap)
	for i, l := range side {
		left := pad
		if gap > 0 && i < len(s.art) {
			left = s.art[i] + strings.Repeat(" ", gap-lipgloss.Width(s.art[i]))
		}
		side[i] = "  " + left + l
	}
	return side[:min(len(side), room)]
}

// Everything about it, leaving out the least important first when it doesn't fit
func (s *sheet) text(wide, room int) []string {
	line := func(st lipgloss.Style, t string) string { return st.Render(short(t, wide)) }
	head := []string{line(strong, s.Name())}
	var facts []string
	for _, f := range []string{s.Rated, s.Released, strings.Join(s.Genres, ", "), length(s.Details)} {
		if f != "" {
			facts = append(facts, f)
		}
	}
	if len(facts) > 0 {
		head = append(head, line(dim, strings.Join(facts, "  ·  ")))
	}
	if s.Score > 0 {
		head = append(head, score(s.Score, s.Votes))
	}
	if s.Tagline != "" && room > len(head)+6 {
		head = append(head, "", line(lipgloss.NewStyle().Italic(true).Foreground(lipgloss.Color("#7C8594")), s.Tagline))
	}
	var people []string
	for _, p := range []struct {
		who  string
		what string
	}{{"By", roles(s.Makers)}, {"With", roles(s.Cast)}} {
		if p.what != "" {
			people = append(people, line(dim, p.who+" "+p.what))
		}
	}
	left := room - len(head) - 1
	if left < 5 {
		people = nil
	}
	left -= len(people) + min(len(people), 1)
	if s.Overview != "" && left > 0 {
		all := strings.Split(lipgloss.NewStyle().Width(wide).Render(s.Overview), "\n")
		if len(all) > left {
			all = all[:left]
			all[left-1] = short(strings.TrimRight(all[left-1], " ")+"……", min(wide, lipgloss.Width(strings.TrimRight(all[left-1], " "))+1))
		}
		head = append(append(head, ""), all...)
	}
	if len(people) > 0 {
		head = append(append(head, ""), people...)
	}
	return head[:max(min(len(head), room), 1)]
}

func length(d tmdb.Details) string {
	switch {
	case d.Kind == tmdb.TV:
		n := len(slices.DeleteFunc(slices.Clone(d.Seasons), func(s int) bool { return s == 0 }))
		out := fmt.Sprintf("%d seasons", n)
		if n == 1 {
			out = "1 season"
		}
		if d.Episodes > 0 {
			out += fmt.Sprintf(", %d episodes", d.Episodes)
		}
		return out
	case d.Minutes >= 60:
		return fmt.Sprintf("%dh %dm", d.Minutes/60, d.Minutes%60)
	case d.Minutes > 0:
		return fmt.Sprintf("%dm", d.Minutes)
	}
	return ""
}

// Colour the score the way TMDB does
func score(n, votes int) string {
	colour := good
	switch {
	case n < 40:
		colour = wrong
	case n < 70:
		colour = lipgloss.NewStyle().Foreground(lipgloss.Color("#FBBF24"))
	}
	out := colour.Bold(true).Render(fmt.Sprintf("%d%%", n)) + " " + colour.Render(strings.Repeat("━", n/10)) + dim.Render(strings.Repeat("─", 10-n/10))
	if votes > 0 {
		out += dim.Render(fmt.Sprintf(" %d votes", votes))
	}
	return out
}

func roles(ps []tmdb.Person) string {
	var out []string
	for _, p := range ps[:min(len(ps), 4)] {
		n := p.Name
		if p.Role != "" {
			n += " (" + p.Role + ")"
		}
		out = append(out, n)
	}
	return strings.Join(out, ", ")
}
