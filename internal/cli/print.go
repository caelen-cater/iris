package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/caelen-cater/iris/internal/format"
	"github.com/caelen-cater/iris/internal/job"
)

// Print one line per event
type printer struct {
	out   io.Writer
	json  bool
	every time.Duration
	// Leave out files already there
	hide  bool
	marks map[string]mark

	start                  time.Time
	saved, skipped, failed int
	planned                int
	bytes                  int64
	dry                    bool
}

type mark struct {
	at   time.Time
	done int64
	kind job.Status
	to   string
}

type line struct {
	Time    time.Time `json:"time"`
	Event   string    `json:"event"`
	Item    string    `json:"item,omitempty"`
	Quality string    `json:"quality,omitempty"`
	Percent *float64  `json:"percent,omitempty"`
	Done    *int64    `json:"done,omitempty"`
	Total   *int64    `json:"total,omitempty"`
	Speed   *int64    `json:"speed,omitempty"`
	ETA     *int64    `json:"eta,omitempty"`
	Size    *int64    `json:"size,omitempty"`
	Path    string    `json:"path,omitempty"`
	Mirror  string    `json:"mirror,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	// Only in JSON, people get it in the reason
	Available []string `json:"available,omitzero"`
	Mirrors   []string `json:"mirrors,omitempty"`
	Planned   *int     `json:"planned,omitempty"`
	Saved     *int     `json:"saved,omitempty"`
	Skipped   *int     `json:"skipped,omitempty"`
	Failed    *int     `json:"failed,omitempty"`
	Took      *int64   `json:"took,omitempty"`
}

func newPrinter(out io.Writer, asJSON bool) *printer {
	return &printer{out: out, json: asJSON, every: 5 * time.Second, marks: map[string]mark{}, start: time.Now()}
}

func (p *printer) event(e job.Event) {
	now := time.Now()
	l := line{Time: now, Event: e.Status.String(), Item: e.Label, Quality: e.Quality, Available: e.Available, Mirror: e.Mirror}
	switch e.Status {
	case job.Fetching, job.Uploading:
		m, ok := p.marks[e.Label]
		first := !ok || m.kind != e.Status || m.to != e.Mirror
		if first {
			m = mark{now, e.Done, e.Status, e.Mirror}
		}
		gap := now.Sub(m.at)
		if !first && gap < p.every && e.Done != e.Total {
			return
		}
		// Say where to watch it from once
		if first || p.json {
			l.Path = e.File
		}
		l.Done = &e.Done
		if e.Total > 0 {
			pc := float64(e.Done*1000/e.Total) / 10
			l.Total, l.Percent = &e.Total, &pc
		}
		if gap > 50*time.Millisecond {
			speed := int64(float64(e.Done-m.done) / gap.Seconds())
			l.Speed = &speed
			if speed > 0 && e.Total > e.Done {
				eta := (e.Total - e.Done) / speed
				l.ETA = &eta
			}
		}
		p.marks[e.Label] = mark{now, e.Done, e.Status, e.Mirror}
	case job.Saved:
		p.places(&l, e)
		p.saved++
	case job.Planned:
		p.places(&l, e)
		if e.Total >= 0 {
			l.Size = &e.Total
			p.bytes += e.Total
		}
		p.planned++
	case job.Skipped:
		p.skipped++
		if p.hide {
			return
		}
		l.Reason = e.Note
	case job.Broken:
		p.failed++
		l.Reason = e.Note
	case job.Waiting:
		delete(p.marks, e.Label)
		l.Reason = e.Note
	case job.Noted:
		l.Reason = e.Note
	}
	if e.Status.Over() {
		delete(p.marks, e.Label)
	}
	p.write(l)
}

// Scripts get the first one as the path and a list if there are more
func (p *printer) places(l *line, e job.Event) {
	l.Path = e.Note
	if p.json && len(e.Places) > 1 {
		l.Path, l.Mirrors = e.Places[0], e.Places
	}
}

func (p *printer) summary() {
	if p.dry {
		p.write(line{Time: time.Now(), Event: "done", Planned: &p.planned, Size: &p.bytes, Skipped: &p.skipped, Failed: &p.failed})
		return
	}
	took := int64(time.Since(p.start).Seconds())
	p.write(line{Time: time.Now(), Event: "done", Saved: &p.saved, Skipped: &p.skipped, Failed: &p.failed, Took: &took})
}

func (p *printer) write(l line) {
	if p.json {
		l.Time = l.Time.Truncate(time.Second)
		b, _ := json.Marshal(l)
		fmt.Fprintf(p.out, "%s\n", b)
		return
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s %-8s", l.Time.Format(time.TimeOnly), l.Event)
	add := func(k, v string) {
		if strings.ContainsAny(v, " \"=\t\n") {
			v = strconv.Quote(v)
		}
		b.WriteString(" " + k + "=" + v)
	}
	if l.Item != "" {
		add("item", l.Item)
	}
	if l.Quality != "" {
		add("quality", l.Quality)
	}
	if l.Percent != nil {
		add("percent", strconv.FormatFloat(*l.Percent, 'f', 1, 64))
	}
	if l.Done != nil {
		add("done", format.Size(*l.Done))
	}
	if l.Total != nil {
		add("total", format.Size(*l.Total))
	}
	if l.Speed != nil {
		add("speed", format.Size(*l.Speed)+"/s")
	}
	if l.ETA != nil {
		add("eta", format.Span(*l.ETA))
	}
	if l.Planned != nil {
		add("planned", strconv.Itoa(*l.Planned))
	}
	if l.Size != nil {
		add("size", format.Size(*l.Size))
	}
	if l.Mirror != "" {
		add("mirror", l.Mirror)
	}
	if l.Path != "" {
		add("path", l.Path)
	}
	if l.Reason != "" {
		add("reason", l.Reason)
	}
	if l.Saved != nil {
		add("saved", strconv.Itoa(*l.Saved))
	}
	if l.Skipped != nil {
		add("skipped", strconv.Itoa(*l.Skipped))
	}
	if l.Failed != nil {
		add("failed", strconv.Itoa(*l.Failed))
	}
	if l.Took != nil {
		add("took", format.Span(*l.Took))
	}
	fmt.Fprintln(p.out, b.String())
}
