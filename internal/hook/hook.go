package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/library"
	"github.com/caelen-cater/iris/internal/nomdex"
)

// Details are sent to every hook, empty or 0 when they don't apply
type Details struct {
	Event string `json:"event"`
	Title string `json:"title"`
	Year  string `json:"year"`
	Type  string `json:"type"`
	ID    string `json:"id"`
	TMDB  int    `json:"tmdb_id"`
	// Text because something added can cover a range like 1-3
	Season  string `json:"season"`
	Episode string `json:"episode"`
	Quality string `json:"quality"`
	Size    int64  `json:"size"`
	File    string `json:"file"`
	Error   string `json:"error"`
}

func For(m nomdex.Media) Details {
	return Details{Title: m.Title, Year: m.Year, Type: string(m.Kind), ID: m.ID, TMDB: m.TMDB}
}

// Example makes up details for a test
func Example(c config.Config, event string) Details {
	if event == "queue-finished" {
		return Details{Event: event}
	}
	m := nomdex.Media{Kind: nomdex.TV, ID: "ex4mp7e5", TMDB: 1234, Title: "Example Show", Year: "2020"}
	d := For(m)
	d.Event, d.Season, d.Episode = event, "1", "2"
	if event == "added" {
		return d
	}
	d.Quality, d.Size = "1080p", 1_500_000_000
	d.File = library.EpisodePath(c.DownloadDir, m, nomdex.Episode{Season: 1, Number: 2, Name: "Example Episode"}) + ".mkv"
	if event == "failed" {
		d.Error = "this is only a test"
	}
	return d
}

func (d Details) vars() [][2]string {
	num := func(n int64) string {
		if n == 0 {
			return ""
		}
		return strconv.FormatInt(n, 10)
	}
	return [][2]string{
		{"IRIS_EVENT", d.Event}, {"IRIS_TITLE", d.Title}, {"IRIS_YEAR", d.Year}, {"IRIS_TYPE", d.Type},
		{"IRIS_ID", d.ID}, {"IRIS_TMDB_ID", num(int64(d.TMDB))}, {"IRIS_SEASON", d.Season}, {"IRIS_EPISODE", d.Episode},
		{"IRIS_QUALITY", d.Quality}, {"IRIS_SIZE", num(d.Size)}, {"IRIS_FILE", d.File}, {"IRIS_ERROR", d.Error},
	}
}

// Runner starts hooks in the background, a nil one does nothing
type Runner struct {
	wg    sync.WaitGroup
	slots chan struct{}

	mu   sync.Mutex
	last map[string]chan struct{}
	warn func(string)
	said string
}

func New(warn func(string)) *Runner {
	return &Runner{slots: make(chan struct{}, 8), last: map[string]chan struct{}{}, warn: warn}
}

// Fire runs the commands set for an event and returns straight away
func (r *Runner) Fire(d Details) {
	if r == nil {
		return
	}
	// Keep events for the same file in order
	key := fmt.Sprint(d.Type, d.ID, " ", d.Season, " ", d.Episode)
	done := make(chan struct{})
	r.mu.Lock()
	before := r.last[key]
	r.last[key] = done
	r.mu.Unlock()
	r.wg.Go(func() {
		defer close(done)
		if before != nil {
			<-before
		}
		c, err := config.Load()
		if err != nil || len(c.Hooks[d.Event]) == 0 {
			return
		}
		r.slots <- struct{}{}
		defer func() { <-r.slots }()
		for _, command := range c.Hooks[d.Event] {
			if _, err := Run(c, command, d); err != nil {
				r.tell(oneLine(hide(c, fmt.Sprintf("%s hook %v (%s)", d.Event, err, command)), 300))
			}
		}
	})
}

// Wait for hooks that are still running
func (r *Runner) Wait() {
	if r != nil {
		r.wg.Wait()
	}
}

func (r *Runner) tell(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.said = s
	if r.warn != nil {
		r.warn(s)
	}
}

// Warning gives the latest one
func (r *Runner) Warning() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.said
}

// Swap where warnings go and return the old place
func (r *Runner) Swap(warn func(string)) func(string) {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	old := r.warn
	r.warn = warn
	return old
}

// Run one command and return what it printed
func Run(c config.Config, command string, d Details) (string, error) {
	limit := time.Duration(c.HookTimeout) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	d.Error = hide(c, d.Error)
	in, err := json.Marshal(d)
	if err != nil {
		return "", err
	}
	// A file lets programs started by the hook keep running after it ends
	out, err := os.CreateTemp("", "iris-hook-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	cmd := shell(ctx, command)
	cmd.Env = environ(c, d)
	cmd.Stdin = bytes.NewReader(append(in, '\n'))
	cmd.Stdout, cmd.Stderr = out, out
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	text := hide(c, tail(out))
	switch {
	case ctx.Err() != nil:
		return text, fmt.Errorf("took longer than %s and was stopped", limit)
	case err == nil || errors.Is(err, exec.ErrWaitDelay):
		return text, nil
	}
	if lines := strings.Split(strings.TrimSpace(text), "\n"); lines[len(lines)-1] != "" {
		return text, fmt.Errorf("failed: %w, %s", err, lines[len(lines)-1])
	}
	return text, fmt.Errorf("failed: %w", err)
}

func tail(f *os.File) string {
	const most = 8 << 10
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	b, _ := io.ReadAll(io.NewSectionReader(f, max(st.Size()-most, 0), most))
	return strings.ToValidUTF8(string(b), "")
}

// Add the details, without any from another hook
func environ(c config.Config, d Details) []string {
	var out []string
	own := map[string]bool{}
	for _, v := range d.vars() {
		own[v[0]] = true
		out = append(out, v[0]+"="+strings.ReplaceAll(v[1], "\x00", ""))
	}
	return append(out, slices.DeleteFunc(Clean(c), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return own[strings.ToUpper(k)]
	})...)
}

// Clean is the environment without keys or proxies, for starting other programs
func Clean(c config.Config) []string {
	return slices.DeleteFunc(os.Environ(), func(kv string) bool {
		k, v, _ := strings.Cut(kv, "=")
		return strings.HasSuffix(strings.ToUpper(k), "_PROXY") || hide(c, v) != v
	})
}

func secrets(c config.Config) (out []string) {
	for _, f := range c.Fields() {
		if f.Secret {
			out = append(out, f.Get(c))
		}
	}
	// Add-on URLs often have keys and settings in them
	for _, s := range c.Services {
		out = append(out, s.URL)
		for _, part := range strings.FieldsFunc(s.URL, func(r rune) bool { return strings.ContainsRune("/|,&?;", r) }) {
			_, value, set := strings.Cut(part, "=")
			switch {
			case set && len(value) >= 6:
				out = append(out, value)
			case !set && len(part) >= 16 && part != s.Name():
				out = append(out, part)
			}
		}
	}
	if u, err := config.ParseProxy(c.Proxy); err == nil {
		out = append(out, u.String(), u.Host)
		if p, ok := u.User.Password(); ok {
			out = append(out, p)
		}
	}
	return out
}

func hide(c config.Config, s string) string {
	for _, x := range secrets(c) {
		// Short ones could be part of any word
		if x != "" && (s == x || len(x) >= 6) {
			s = strings.ReplaceAll(s, x, "***")
		}
	}
	return s
}

func oneLine(s string, most int) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) > most {
		return string(r[:most-1]) + "…"
	}
	return string(r)
}
