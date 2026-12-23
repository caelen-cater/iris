package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/library"
	"github.com/caelen-cater/iris/internal/tmdb"
)

// Hooks can print warnings at the same time as a command
type shared struct {
	mu sync.Mutex
	io.Writer
}

func (s *shared) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Writer.Write(b)
}

func (a *app) warn(to io.Writer) func(string) {
	return func(s string) {
		if a.json {
			json.NewEncoder(to).Encode(map[string]string{"event": "warning", "reason": s})
			return
		}
		fmt.Fprintln(to, "warning:", s)
	}
}

func (a *app) hookCommands() *cobra.Command {
	c := &cobra.Command{Use: "hooks", Short: "Show and test the commands that run when something happens"}
	c.AddCommand(
		&cobra.Command{Use: "list", Short: "Show what's set up", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error {
				cfg, err := a.load()
				if err != nil {
					return err
				}
				rows := [][]string{{"EVENT", "COMMAND"}}
				for _, e := range config.HookEvents {
					for _, command := range cfg.Hooks[e] {
						if a.json {
							a.object(map[string]string{"event": e, "command": command})
						}
						rows = append(rows, []string{e, command})
					}
				}
				switch {
				case a.json:
				case len(rows) == 1:
					p, err := config.Path()
					if err != nil {
						return err
					}
					fmt.Fprintf(a.out, "no hooks yet, add them under [hooks] in %s\n", p)
				default:
					a.table(rows)
				}
				return nil
			}},
		&cobra.Command{Use: "test <event>", Short: "Run an event's hooks with made up details", ValidArgs: config.HookEvents, Args: cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				if !slices.Contains(config.HookEvents, args[0]) {
					return setup{fmt.Errorf("there's no event called %q, use %s", args[0], strings.Join(config.HookEvents, ", "))}
				}
				cfg, err := a.load()
				if err != nil {
					return err
				}
				if len(cfg.Hooks[args[0]]) == 0 {
					return setup{fmt.Errorf("nothing is set up for %s", args[0])}
				}
				bad := false
				for _, command := range cfg.Hooks[args[0]] {
					start := time.Now()
					out, err := hook.Run(cfg, command, example(cfg, args[0]))
					took := time.Since(start).Round(time.Millisecond)
					bad = bad || err != nil
					if a.json {
						why := ""
						if err != nil {
							why = err.Error()
						}
						a.object(map[string]any{"event": args[0], "command": command, "ok": err == nil, "error": why, "output": out, "took": took.Seconds()})
						continue
					}
					if err != nil {
						fmt.Fprintf(a.out, "failed %s, %s\n", command, strings.TrimPrefix(err.Error(), "failed: "))
					} else {
						fmt.Fprintf(a.out, "ok %s, took %s\n", command, took)
					}
					for l := range strings.Lines(strings.TrimRight(out, "\n")) {
						fmt.Fprintf(a.out, "    %s\n", strings.TrimRight(l, "\n"))
					}
				}
				if bad {
					return said{errors.New("a hook failed")}
				}
				return nil
			}},
	)
	return c
}

// Make up details for a test
func example(c config.Config, event string) hook.Details {
	if event == "queue-finished" {
		return hook.Details{Event: event}
	}
	m := tmdb.Media{Kind: tmdb.TV, ID: 1234, Title: "Example Show", Year: "2020"}
	d := hook.For(m)
	d.Event, d.Season, d.Episode = event, "1", "2"
	if event == "added" {
		return d
	}
	d.Quality, d.Size = "1080p", 1_500_000_000
	d.File = library.EpisodePath(c.DownloadDir, m, tmdb.Episode{Season: 1, Number: 2, Name: "Example Episode"}) + ".mkv"
	if event == "failed" {
		d.Error = "this is only a test"
	}
	return d
}
