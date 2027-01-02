package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/doctor"
	"github.com/caelen-cater/iris/internal/hook"
	"github.com/caelen-cater/iris/internal/job"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/notice"
	"github.com/caelen-cater/iris/internal/queue"
	"github.com/caelen-cater/iris/internal/service"
	"github.com/caelen-cater/iris/internal/tui"
	"github.com/caelen-cater/iris/internal/update"
	"github.com/caelen-cater/iris/internal/worker"
)

// Exit codes
const (
	codeFailed = 1
	codeUsage  = 2
	codeStop   = 130
)

// Error already printed
type said struct{ error }

// Bad config or usage
type setup struct{ error }

func (e setup) Unwrap() error { return e.error }

type app struct {
	in   io.Reader
	out  io.Writer
	json bool
	// Profile from the command line
	profile string
	hooks   *hook.Runner
	// Swapped in tests
	newRunner func(config.Config, func(job.Event)) (*job.Runner, error)
	newDoctor func(config.Config) (*doctor.Doctor, error)
	install   func() error
	updates   func(proxy string) (update.Client, error)
}

func Main(version string, args []string, out, errOut io.Writer) int {
	netx.SetVersion(version)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A second Ctrl+C quits without waiting
	context.AfterFunc(ctx, stop)
	a := &app{in: os.Stdin, out: out, newRunner: job.New, newDoctor: doctor.New, install: service.Install, updates: update.New}
	// Only mention updates to people, and the full-screen version does it by itself
	if len(args) > 0 && args[0] != "update" && !slices.Contains(args, "--json") && errOut == os.Stderr && term.IsTerminal(int(os.Stderr.Fd())) {
		defer a.tip(ctx, version, errOut)()
	}
	return run(ctx, a, version, args, errOut)
}

func run(ctx context.Context, a *app, version string, args []string, errOut io.Writer) int {
	ran, errOut := false, io.Writer(&shared{Writer: errOut})
	root := a.root(version)
	root.SetArgs(args)
	root.SetOut(a.out)
	root.SetErr(errOut)
	off := root.PersistentFlags().Bool("no-hooks", false, "don't run any hooks this time")
	debug := root.PersistentFlags().Bool("debug", false, "show each connection, without keys or links")
	defer netx.Debug(nil)
	root.PersistentPreRun = func(*cobra.Command, []string) {
		ran = true
		if *debug {
			netx.Debug(a.debugTo(errOut))
		}
		if !*off {
			a.hooks = hook.New(a.warn(errOut))
		}
	}
	// Let hooks finish before leaving
	defer func() { a.hooks.Wait() }()
	err := root.ExecuteContext(ctx)
	if err == nil {
		return 0
	}
	code := codeFailed
	var s setup
	var bad nomdex.BadID
	var quiet said
	switch {
	case ctx.Err() != nil:
		code, err = codeStop, errors.New("stopped, run it again to carry on")
	case !ran || errors.As(err, &s) || errors.As(err, &bad) || errors.Is(err, job.ErrNoSeasons):
		code = codeUsage
	}
	switch {
	case errors.As(err, &quiet):
	case slices.Contains(args, "--json"):
		json.NewEncoder(errOut).Encode(map[string]any{"event": "error", "reason": err.Error(), "code": code})
	default:
		fmt.Fprintln(errOut, "error:", err)
	}
	return code
}

const about = `================================================
          Iris - Media Downloader CLI
================================================

Download films and shows into a tidy library.

Learn more at https://caelen.dev
Source available at: https://github.com/caelen-cater/iris
Licensed under the Apache License, Version 2.0`

func (a *app) root(version string) *cobra.Command {
	root := &cobra.Command{
		Use:           "iris",
		Short:         "Download films and shows into a tidy library",
		Long:          about,
		Version:       version,
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if a.out == os.Stdout && term.IsTerminal(int(os.Stdout.Fd())) && term.IsTerminal(int(os.Stdin.Fd())) {
				if c.Flags().Changed("debug") {
					return setup{errors.New("--debug needs a command, like: iris doctor --debug")}
				}
				if _, err := a.load(); err != nil {
					return err
				}
				return tui.Run(c.Context(), version, a.profile, a.hooks)
			}
			return c.Help()
		},
	}
	root.PersistentFlags().BoolVar(&a.json, "json", false, "one JSON object per line")
	a.profileFlag(root)
	root.AddCommand(a.setup(), a.doctor(), a.search(), a.get(), a.add(), a.queue(), a.missing(), a.check(), a.notices(), a.services(), a.mirrors(), a.profiles(), a.hookCommands(), a.config(), a.worker(), a.update(version))
	return root
}

func (a *app) load() (config.Config, error) {
	c, err := config.Load()
	if err == nil {
		c, err = c.With(a.profile)
	}
	if err != nil {
		return c, setup{err}
	}
	return c, nil
}

func (a *app) profileFlag(c *cobra.Command) {
	c.Flags().StringVarP(&a.profile, "profile", "p", "", "use a saved set of settings")
}

func (a *app) runner(on func(job.Event)) (*job.Runner, error) {
	c, err := a.load()
	if err != nil {
		return nil, err
	}
	if m := c.Missing(); len(m) > 0 {
		return nil, setup{fmt.Errorf("%s not set, run: iris setup", strings.Join(m, ", "))}
	}
	r, err := a.newRunner(c, on)
	if err == nil {
		r.Hooks = a.hooks
	}
	return r, err
}

func (a *app) table(rows [][]string) {
	w := tabwriter.NewWriter(a.out, 0, 0, 2, ' ', 0)
	for _, r := range rows {
		fmt.Fprintln(w, strings.Join(r, "\t"))
	}
	w.Flush()
}

func (a *app) object(v any) error { return json.NewEncoder(a.out).Encode(v) }

// Read an ID, with movie or tv before it if it's a TMDB number
func target(args []string) (k nomdex.Kind, id string, err error) {
	if len(args) == 2 {
		switch args[0] {
		case "movie", "film":
			k = nomdex.Movie
		case "tv", "show":
			k = nomdex.TV
		default:
			return "", "", setup{fmt.Errorf("%q should be movie or tv", args[0])}
		}
		args = args[1:]
	}
	id = strings.TrimSpace(args[0])
	if _, err := strconv.Atoi(id); err == nil && k == "" {
		return "", "", setup{fmt.Errorf("%s could be a film or a show, use tmdb:movie:%[1]s or tmdb:tv:%[1]s", id)}
	}
	if id == "" || id == "movie" || id == "tv" {
		return "", "", setup{errors.New("there's no ID there, use iris search to find one")}
	}
	return k, nomdex.Ask(k, id), nil
}

type pick struct {
	seasons, episodes, quality string
	priority                   int
	noPriority                 bool
}

func (p *pick) flags(c *cobra.Command) {
	c.Flags().StringVarP(&p.seasons, "season", "s", "", "seasons, like 2, 1-3, 1,4 or ~2 for all but 2")
	c.Flags().StringVarP(&p.episodes, "episode", "e", "", "episodes, same format, needs one season")
	c.Flags().StringVarP(&p.quality, "quality", "q", "", "only get this one, like 4k or 1080p, or best for the highest there is")
	c.Flags().IntVar(&p.priority, "priority", 1, "episodes to finish before the rest start, instead of the setting")
	c.Flags().BoolVar(&p.noPriority, "no-priority", false, "download every episode side by side")
}

func (p *pick) check(k nomdex.Kind) error {
	if k == nomdex.Movie && (p.seasons != "" || p.episodes != "") {
		return job.ErrNoSeasons
	}
	if p.episodes != "" && p.seasons == "" {
		return setup{errors.New("--episode needs --season")}
	}
	if _, err := config.ParseQuality(p.quality); err != nil {
		return setup{err}
	}
	return nil
}

// Read --priority and --no-priority, nil means use the setting
func (p *pick) first(c *cobra.Command) (*int, error) {
	set := c.Flags().Changed("priority")
	switch {
	case set && p.noPriority:
		return nil, setup{errors.New("use --priority or --no-priority, not both")}
	case p.noPriority:
		return new(int), nil
	case !set:
		return nil, nil
	}
	f, err := config.FindField("priority")
	if err != nil {
		return nil, err
	}
	var test config.Config
	if err := f.Set(&test, strconv.Itoa(p.priority)); err != nil {
		return nil, setup{fmt.Errorf("--priority: %w", err)}
	}
	return &p.priority, nil
}

func (a *app) search() *cobra.Command {
	return &cobra.Command{
		Use: "search <title or id>", Short: "Find a film or show and its ID", Args: cobra.MinimumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			r, err := a.runner(nil)
			if err != nil {
				return err
			}
			r.Nomdex.Patience = 0
			ms, err := r.Nomdex.Search(c.Context(), strings.Join(args, " "))
			if err != nil {
				return err
			}
			rows := [][]string{{"KIND", "ID", "YEAR", "TITLE"}}
			for _, m := range ms {
				if a.json {
					a.object(map[string]any{"kind": m.Kind, "id": m.ID, "year": m.Year, "title": m.Title})
				}
				rows = append(rows, []string{string(m.Kind), m.ID, m.Year, m.Title})
			}
			if len(ms) == 0 {
				return errors.New("nothing found")
			}
			if !a.json {
				a.table(rows)
			}
			return nil
		},
	}
}

func (a *app) get() *cobra.Command {
	var p pick
	var output string
	var dry bool
	c := &cobra.Command{
		Use: "get <id>", Short: "Download now", Args: cobra.RangeArgs(1, 2),
		Example: "  iris get tt0063350\n  iris get <id> -s 1 -e 2-5\n  iris get tt0063350 --output /srv/film.mp4",
		RunE: func(c *cobra.Command, args []string) error {
			k, id, err := target(args)
			if err == nil {
				err = p.check(k)
			}
			if err != nil {
				return err
			}
			first, err := p.first(c)
			if err != nil {
				return err
			}
			return a.jobs(c.Context(), false, dry, func(r *job.Runner) error {
				return r.Run(c.Context(), job.Request{Kind: k, ID: id, Seasons: p.seasons, Episodes: p.episodes,
					Quality: p.quality, Priority: first, Output: output, DryRun: dry})
			})
		},
	}
	p.flags(c)
	a.profileFlag(c)
	c.Flags().BoolVar(&dry, "dry-run", false, dryHelp)
	c.Flags().StringVarP(&output, "output", "o", "", "exact file to write, for one film or episode")
	return c
}

const dryHelp = "show the file, size and where it would go without downloading"

// Print events and a summary
func (a *app) jobs(ctx context.Context, hide, dry bool, fn func(*job.Runner) error) error {
	p := newPrinter(a.out, a.json)
	p.hide, p.dry = hide, dry
	r, err := a.runner(p.event)
	if err != nil {
		return err
	}
	err = fn(r)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var f job.Failures
	if err != nil && !errors.As(err, &f) {
		return err
	}
	p.summary()
	if err != nil {
		return said{err}
	}
	return nil
}

func (a *app) add() *cobra.Command {
	var p pick
	c := &cobra.Command{
		Use: "add <id>", Short: "Add to the queue", Args: cobra.RangeArgs(1, 2),
		RunE: func(c *cobra.Command, args []string) error {
			k, id, err := target(args)
			if err == nil {
				err = p.check(k)
			}
			if err != nil {
				return err
			}
			first, err := p.first(c)
			if err != nil {
				return err
			}
			r, err := a.runner(nil)
			if err != nil {
				return err
			}
			r.Nomdex.Patience = 0
			m, err := r.Nomdex.Get(c.Context(), id)
			if err == nil {
				err = job.Request{Kind: k, Seasons: p.seasons, Episodes: p.episodes}.Fits(m)
			}
			if err != nil {
				return err
			}
			q, err := queue.Open()
			if err != nil {
				return err
			}
			it, err := q.Add(queue.Item{Kind: m.Kind, Media: m.ID, TMDB: m.TMDB, Title: m.Name(), Seasons: p.seasons, Episodes: p.episodes,
				Quality: p.quality, Profile: a.profile, Priority: first})
			if err != nil {
				return fmt.Errorf("%s: %w", m.Name(), err)
			}
			a.hooks.Fire(it.Hook(m))
			if a.json {
				return a.object(it)
			}
			fmt.Fprintf(a.out, "queued id=%d title=%q\n", it.ID, it.Title)
			if all, err := q.Paused(); err == nil && all {
				fmt.Fprintln(a.out, "the queue is paused, carry on with: iris queue resume")
			}
			if _, ok := worker.Current(); !ok {
				fmt.Fprintln(a.out, "no worker is running, start one with: iris worker install")
			}
			return nil
		},
	}
	p.flags(c)
	a.profileFlag(c)
	return c
}

func (a *app) queue() *cobra.Command {
	each := func(use, short string, fn func(queue.Queue, int) error) *cobra.Command {
		return &cobra.Command{Use: use + " <id>...", Short: short, Args: cobra.MinimumNArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				q, err := queue.Open()
				if err != nil {
					return err
				}
				for _, s := range args {
					id, err := strconv.Atoi(s)
					if err != nil {
						return setup{fmt.Errorf("%q isn't a queue ID", s)}
					}
					if err := fn(q, id); err != nil {
						return err
					}
				}
				return nil
			}}
	}
	c := &cobra.Command{Use: "queue", Short: "Show the queue", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			q, err := queue.Open()
			if err != nil {
				return err
			}
			items, err := q.Items()
			if err != nil {
				return err
			}
			all, err := q.Paused()
			if err != nil {
				return err
			}
			for i := range items {
				items[i] = items[i].Shown(all)
			}
			if all && !a.json {
				fmt.Fprintln(a.out, "the queue is paused, carry on with: iris queue resume")
			}
			if a.json {
				for _, it := range items {
					a.object(it)
				}
				return nil
			}
			if len(items) == 0 {
				fmt.Fprintln(a.out, "queue is empty")
				return nil
			}
			rows := [][]string{{"ID", "STATE", "KIND", "MEDIA", "TITLE", "DETAIL"}}
			for _, it := range items {
				rows = append(rows, []string{strconv.Itoa(it.ID), string(it.State), string(it.Kind), it.Media, it.Title, detail(it)})
			}
			a.table(rows)
			return nil
		}}
	c.AddCommand(
		each("remove", "Take items out", queue.Queue.Remove),
		each("retry", "Try failed items again now", queue.Queue.Retry),
		a.pause("pause", "Pause the whole queue, or only some items", true),
		a.pause("resume", "Carry on with the whole queue, or only some items", false),
		&cobra.Command{Use: "run", Short: "Work through the queue once, then exit", Args: cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error { return a.work(c.Context(), true) }},
	)
	return c
}

func detail(it queue.Item) string {
	var d []string
	if it.Profile != "" {
		d = append(d, "profile "+it.Profile)
	}
	if it.Quality != "" {
		d = append(d, "quality "+it.Quality)
	}
	for _, k := range slices.Sorted(maps.Keys(it.Settings)) {
		d = append(d, k+" "+it.Settings[k])
	}
	if it.Seasons != "" {
		d = append(d, "season "+it.Seasons)
	}
	if it.Episodes != "" {
		d = append(d, "episode "+it.Episodes)
	}
	if it.Error != "" {
		d = append(d, it.Error)
	}
	if it.State == queue.Waiting && time.Until(it.RetryAt) > 0 {
		d = append(d, "trying again at "+it.RetryAt.Local().Format("15:04"))
	}
	return strings.Join(d, ", ")
}

func (a *app) work(ctx context.Context, drain bool) error {
	c, err := a.load()
	if err != nil {
		return err
	}
	if drain {
		if _, err := a.runner(nil); err != nil {
			return err
		}
	}
	q, err := queue.Open()
	if err != nil {
		return err
	}
	p := newPrinter(a.out, a.json)
	w := worker.New(q, c.Parallel)
	w.On, w.Hooks = p.event, a.hooks
	w.Runner = func(on func(job.Event)) (*job.Runner, error) { return a.runner(on) }
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	if exe, err := os.Executable(); err == nil && !drain {
		// Stop when updated so the service starts the new version
		go func() {
			if update.Replaced(ctx, exe, 5*time.Second) {
				stop(errReplaced)
			}
		}()
	}
	failed, err := w.Run(ctx, drain)
	if context.Cause(ctx) == errReplaced {
		return errReplaced
	}
	if err != nil {
		return err
	}
	p.summary()
	if all, err := q.Paused(); err == nil && all && drain && !a.json {
		fmt.Fprintln(a.out, "the queue is paused, carry on with: iris queue resume")
	}
	if drain && failed > 0 {
		return said{errors.New("some items failed")}
	}
	return nil
}

func (a *app) missing() *cobra.Command {
	var dry bool
	c := &cobra.Command{
		Use: "missing [id]...", Short: "Fill the gaps in shows you have, or only the ones given",
		RunE: func(c *cobra.Command, args []string) error {
			var ids []string
			for _, s := range args {
				_, id, err := target([]string{"tv", s})
				if err != nil {
					return err
				}
				ids = append(ids, id)
			}
			return a.jobs(c.Context(), true, dry, func(r *job.Runner) error {
				if len(ids) == 0 {
					var err error
					if ids, err = r.Shows(c.Context()); err != nil {
						return err
					}
				}
				var all job.Failures
				for _, id := range ids {
					err := r.Run(c.Context(), job.Request{Kind: nomdex.TV, ID: id, DryRun: dry})
					var f job.Failures
					if err != nil && !errors.As(err, &f) {
						r.On(job.Event{Status: job.Broken, Label: "tv " + id, Note: err.Error()})
						f = job.Failures{Of: 1, Errs: []error{err}}
					}
					all.Of += f.Of
					all.Errs = append(all.Errs, f.Errs...)
					if c.Context().Err() != nil {
						return c.Context().Err()
					}
				}
				if len(all.Errs) > 0 {
					return all
				}
				return nil
			})
		},
	}
	c.Flags().BoolVar(&dry, "dry-run", false, dryHelp)
	a.profileFlag(c)
	return c
}

func (a *app) check() *cobra.Command {
	var fix bool
	c := &cobra.Command{
		Use: "check [title]", Short: "Find incomplete or broken files, in everything or one title",
		Example: "  iris check\n  iris check Night of the Living Dead --fix",
		RunE: func(c *cobra.Command, args []string) error {
			cfg, err := a.load()
			if err != nil {
				return err
			}
			bad, err := job.Check(cfg.DownloadDir, strings.Join(args, " "))
			if err != nil {
				return err
			}
			if fix && len(bad) > 0 {
				return a.jobs(c.Context(), false, false, func(r *job.Runner) error {
					f := job.Failures{Of: len(bad)}
					for _, d := range bad {
						if err := r.Repair(c.Context(), d); err != nil {
							r.On(job.Event{Status: job.Broken, Label: d.Path, Note: err.Error()})
							f.Errs = append(f.Errs, err)
						}
					}
					if len(f.Errs) > 0 {
						return f
					}
					return nil
				})
			}
			for _, d := range bad {
				newPrinter(a.out, a.json).write(line{Time: time.Now(), Event: "damaged", Path: d.Path, Reason: d.Why.Error()})
			}
			if len(bad) > 0 {
				return said{errors.New("damaged files")}
			}
			if !a.json {
				fmt.Fprintln(a.out, "no damaged files")
			}
			return nil
		},
	}
	a.profileFlag(c)
	c.Flags().BoolVar(&fix, "fix", false, "download damaged files again, the old one stays until the new one is complete")
	return c
}

func (a *app) notices() *cobra.Command {
	c := &cobra.Command{Use: "notices", Short: "Show message clips the service sent instead of a video", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			ns, err := notice.List()
			if err != nil {
				return err
			}
			rows := [][]string{{"HASH", "MEANS", "SECONDS", "SENT FOR"}}
			for _, n := range ns {
				if a.json {
					a.object(n)
				}
				rows = append(rows, []string{n.Hash[:12], string(n.Kind), strconv.Itoa(n.Seconds), n.For})
			}
			switch {
			case a.json:
			case len(ns) == 0:
				fmt.Fprintln(a.out, "none seen yet")
			default:
				a.table(rows)
			}
			return nil
		}}
	c.AddCommand(&cobra.Command{
		Use: "set <hash> pending|account|removed", Short: "Say what a clip means", Args: cobra.ExactArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			n, err := notice.Set(args[0], notice.Kind(args[1]))
			if err != nil {
				return setup{err}
			}
			fmt.Fprintf(a.out, "%s means %s\n", n.Hash[:12], n.Kind)
			return nil
		},
	})
	return c
}

func (a *app) config() *cobra.Command {
	set := &cobra.Command{Use: "set <setting> [value]", Short: "Change a setting, leave the value out to type it privately", Args: cobra.RangeArgs(1, 2),
		Example: "  iris config set quality 4k\n  iris config set quality 1080p --profile laptop",
		RunE: func(c *cobra.Command, args []string) error {
			f, err := config.FindField(args[0])
			if err != nil {
				return setup{err}
			}
			// Leave the profile out so its settings don't end up in the normal ones
			cfg, err := config.Load()
			if err != nil {
				return setup{err}
			}
			key := cfg.SearchKey
			var v string
			if len(args) == 2 {
				v = args[1]
			} else if v, err = ask(f.Key); err != nil {
				return err
			}
			if a.profile != "" {
				err = cfg.SetProfile(a.profile, f.Key, v)
			} else {
				err = f.Set(&cfg, v)
			}
			if err != nil {
				return setup{err}
			}
			if err := cfg.Save(); err != nil {
				return err
			}
			if f.Key == "search_url" && key != "" && cfg.SearchKey == "" && !a.json {
				fmt.Fprintln(a.out, "Removed search_key because it was for the old server. If this one needs a key, run iris config set search_key")
			}
			return nil
		}}
	a.profileFlag(set)
	c := &cobra.Command{Use: "config", Short: "Show settings, with keys hidden", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cfg, err := a.load()
			if err != nil {
				return err
			}
			rows, obj := [][]string{}, map[string]string{}
			for _, f := range cfg.Fields() {
				v := f.Show(cfg)
				obj[f.Key] = v
				if v == "" {
					v = "-"
				}
				rows = append(rows, []string{f.Key, v, f.Help})
			}
			if a.json {
				return a.object(obj)
			}
			a.table(rows)
			return nil
		}}
	c.AddCommand(
		set,
		&cobra.Command{Use: "path", Short: "Where the config file is", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error {
				p, err := config.Path()
				if err == nil {
					fmt.Fprintln(a.out, p)
				}
				return err
			}},
	)
	a.profileFlag(c)
	return c
}

func ask(what string) (string, error) {
	in := int(os.Stdin.Fd())
	if !term.IsTerminal(in) {
		s, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err == io.EOF {
			err = nil
		}
		return s, err
	}
	fmt.Fprintf(os.Stderr, "%s: ", what)
	b, err := term.ReadPassword(in)
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

func (a *app) worker() *cobra.Command {
	c := &cobra.Command{Use: "worker", Short: "Watch the queue and download whatever lands in it", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error { return a.work(c.Context(), false) }}
	c.AddCommand(
		&cobra.Command{Use: "install", Short: "Run the worker in the background, now and at every login", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error {
				if _, err := a.runner(nil); err != nil {
					return err
				}
				if err := a.install(); err != nil {
					return err
				}
				fmt.Fprintln(a.out, "worker installed and running")
				return nil
			}},
		&cobra.Command{Use: "uninstall", Short: "Stop and remove the background worker", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error { return service.Uninstall() }},
		&cobra.Command{Use: "status", Short: "Show what the worker is doing", Args: cobra.NoArgs,
			RunE: func(*cobra.Command, []string) error {
				s, up := worker.Current()
				if a.json {
					return a.object(map[string]any{"running": up, "installed": service.Installed(), "state": s})
				}
				fmt.Fprintf(a.out, "running=%t installed=%t\n", up, service.Installed())
				if up && s.Problem != "" {
					fmt.Fprintf(a.out, "problem=%q\n", s.Problem)
				}
				if up && s.Warning != "" {
					fmt.Fprintf(a.out, "warning=%q\n", s.Warning)
				}
				for _, x := range s.Active {
					if up {
						p := newPrinter(a.out, false)
						l := line{Time: time.Now(), Event: x.Status.String(), Item: x.Label, Quality: x.Quality, Reason: x.Note, Done: &x.Done}
						if x.Total > 0 {
							pc := float64(x.Done*1000/x.Total) / 10
							l.Total, l.Percent = &x.Total, &pc
						}
						p.write(l)
					}
				}
				return nil
			}},
	)
	return c
}
