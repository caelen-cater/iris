package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/doctor"
	"github.com/caelen-cater/iris/internal/service"
)

func (a *app) doctor() *cobra.Command {
	return &cobra.Command{
		Use: "doctor", Short: "Test your settings, accounts and worker", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cfg, err := config.Load()
			if err != nil {
				a.result(doctor.Result{Check: "config", State: doctor.Fail, Detail: err.Error(), Fix: "Correct it, or delete the file and run: iris setup"})
				return said{err}
			}
			d, err := a.newDoctor(cfg)
			if err != nil {
				return err
			}
			if n := d.Run(c.Context(), a.result); n > 0 {
				return said{fmt.Errorf("%d checks failed", n)}
			}
			return c.Context().Err()
		},
	}
}

func (a *app) result(r doctor.Result) {
	if a.json {
		a.object(r)
		return
	}
	fmt.Fprintf(a.out, "%-5s %-12s %s\n", r.State, r.Check, r.Detail)
	if r.Fix != "" {
		fmt.Fprintf(a.out, "%-5s %-12s %s\n", "", "fix", r.Fix)
	}
}

type asker struct {
	out io.Writer
	in  *bufio.Reader
	tty bool
}

func (q asker) line(label string, secret bool) (string, error) {
	fmt.Fprint(q.out, label+": ")
	if secret && q.tty {
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(q.out)
		return strings.TrimSpace(string(b)), err
	}
	s, err := q.in.ReadString('\n')
	if err == io.EOF && s != "" {
		err = nil
	}
	if !q.tty {
		fmt.Fprintln(q.out)
	}
	return strings.TrimSpace(s), err
}

func (q asker) yes(label string, normally bool) (bool, error) {
	hint := " [y/N]"
	if normally {
		hint = " [Y/n]"
	}
	s, err := q.line(label+hint, false)
	if s == "" {
		return normally, err
	}
	return strings.HasPrefix(strings.ToLower(s), "y"), err
}

func (a *app) setup() *cobra.Command {
	return &cobra.Command{
		Use: "setup", Short: "Enter your keys and settings, testing each one", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			cfg, err := a.load()
			if err != nil {
				return err
			}
			q := asker{out: a.out, in: bufio.NewReader(a.in), tty: a.in == os.Stdin && term.IsTerminal(int(os.Stdin.Fd()))}
			for _, s := range []struct {
				key, label string
				test       func(*doctor.Doctor, context.Context) doctor.Result
			}{
				{"search_key", "TMDB read token or API key", (*doctor.Doctor).Token},
				{"services", "Stremio add-on URL, with a space between them if you have more", (*doctor.Doctor).Service},
				{"download_dir", "Download folder", (*doctor.Doctor).Folder},
			} {
				if s.key == "search_key" && !cfg.OnTMDB() {
					if d, err := a.newDoctor(cfg); err == nil {
						a.result(d.Token(c.Context()))
					}
					continue
				}
				if err := a.askFor(c.Context(), q, &cfg, s.key, s.label, s.test); err != nil {
					if errors.Is(err, io.EOF) {
						return setup{fmt.Errorf("setup stopped before %s, run it again to finish", s.key)}
					}
					return err
				}
			}
			if err := a.askOptional(q, &cfg, "rd_key", "Real-Debrid API key to check your subscription with, Enter for none"); err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if d, err := a.newDoctor(cfg); err == nil && cfg.RDKey != "" {
				a.result(d.Debrid(c.Context()))
			}
			for _, s := range [][2]string{
				{"audio_languages", "Preferred audio languages, like en, ja. Enter for any"},
				{"subtitle_languages", "Preferred subtitle languages. Enter for any"},
			} {
				if err := a.askOptional(q, &cfg, s[0], s[1]); err != nil && !errors.Is(err, io.EOF) {
					return err
				}
			}
			if !service.Installed() {
				yes, err := q.yes("Run downloads in the background", true)
				if err != nil && !errors.Is(err, io.EOF) {
					return err
				}
				if yes && err == nil {
					if err := a.install(); err != nil {
						a.result(doctor.Result{Check: "worker", State: doctor.Warn, Detail: err.Error(), Fix: "iris worker install"})
					}
				}
			}
			fmt.Fprintln(a.out, "All set. Run iris to search, or iris config for the proxy, or iris mirrors to send files somewhere else")
			return nil
		},
	}
}

func (a *app) askOptional(q asker, cfg *config.Config, key, label string) error {
	f, err := config.FindField(key)
	if err != nil {
		return err
	}
	if now := f.Show(*cfg); now != "" {
		label += " [" + now + "]"
	}
	for {
		v, err := q.line(label, f.Secret)
		if err != nil || v == "" {
			return err
		}
		if err := f.Set(cfg, v); err != nil {
			fmt.Fprintln(a.out, err)
			continue
		}
		return cfg.Save()
	}
}

// Ask until the answer works, saving each one straight away
func (a *app) askFor(ctx context.Context, q asker, cfg *config.Config, key, label string, test func(*doctor.Doctor, context.Context) doctor.Result) error {
	f, err := config.FindField(key)
	if err != nil {
		return err
	}
	if now := f.Show(*cfg); now != "" {
		label += " [" + now + "]"
	}
	for {
		v, err := q.line(label, f.Secret)
		if err != nil {
			return err
		}
		next := *cfg
		if v == "" {
			v = f.Get(next)
		}
		if v == "" {
			fmt.Fprintln(a.out, "This one is needed")
			continue
		}
		if err := f.Set(&next, v); err != nil {
			fmt.Fprintln(a.out, err)
			continue
		}
		d, err := a.newDoctor(next)
		if err != nil {
			return err
		}
		r := test(d, ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		a.result(r)
		if r.State == doctor.Fail {
			keep, err := q.yes("Keep it anyway", false)
			if err != nil {
				return err
			}
			if !keep {
				continue
			}
		}
		if key == "download_dir" {
			a.result(d.Unfinished(ctx))
		}
		*cfg = next
		return cfg.Save()
	}
}
