package cli

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/doctor"
)

func (a *app) services() *cobra.Command {
	c := &cobra.Command{Use: "services", Short: "Show where Iris looks for media, in the order it tries them", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cfg, err := a.load()
			if err != nil {
				return err
			}
			rows := [][]string{{"ORDER", "SERVICE", "USED FOR"}}
			for i, s := range cfg.Services {
				if a.json {
					a.object(map[string]any{"order": i + 1, "service": s.Name(), "for": s.Keys()})
				}
				rows = append(rows, []string{strconv.Itoa(i + 1), s.Name(), s.What()})
			}
			switch {
			case a.json:
			case len(rows) == 1:
				fmt.Fprintln(a.out, "no services yet, add one with: iris services add <stremio add-on url>")
			default:
				a.table(rows)
			}
			return nil
		}}
	var first bool
	var what string
	add := &cobra.Command{Use: "add [url]", Short: "Add a Stremio add-on, leave the URL out to type it privately", Args: cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			cfg, err := a.load()
			if err != nil {
				return err
			}
			var u string
			if len(args) == 1 {
				u = args[0]
			} else if u, err = ask("Stremio add-on URL"); err != nil {
				return err
			}
			u = strings.TrimSpace(u)
			s := config.Service{URL: u}
			if s.For, err = config.ParseTypes(what); err != nil {
				return setup{err}
			}
			if err := cfg.AddService(s, first); err != nil {
				return setup{err}
			}
			if err := cfg.Save(); err != nil {
				return err
			}
			test := cfg
			test.Services = []config.Service{s}
			d, err := a.newDoctor(test)
			if err != nil {
				return err
			}
			r := d.Service(c.Context())
			a.result(r)
			if r.State == doctor.Fail {
				return said{errors.New("added, but it isn't working")}
			}
			return nil
		}}
	add.Flags().BoolVar(&first, "first", false, "try it before the others")
	add.Flags().StringVar(&what, "for", "", "only use it for movies or tv, everything if left out")
	c.AddCommand(add, &cobra.Command{Use: "for <order> <types>", Short: "Change what one is used for, like: iris services for 2 tv", Args: cobra.MinimumNArgs(2),
		RunE: func(_ *cobra.Command, args []string) error {
			cfg, n, err := a.pick(args[0])
			if err != nil {
				return err
			}
			if cfg.Services[n].For, err = config.ParseTypes(strings.Join(args[1:], ",")); err != nil {
				return setup{err}
			}
			return cfg.Save()
		}}, &cobra.Command{Use: "remove <order>", Short: "Remove one by its number in the list", Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			cfg, n, err := a.pick(args[0])
			if err != nil {
				return err
			}
			cfg.Services = slices.Delete(slices.Clone(cfg.Services), n, n+1)
			return cfg.Save()
		}})
	return c
}

// Find a service by its number in the list
func (a *app) pick(order string) (config.Config, int, error) {
	cfg, err := a.load()
	if err != nil {
		return cfg, 0, err
	}
	n, err := strconv.Atoi(order)
	if err != nil || n < 1 || n > len(cfg.Services) {
		return cfg, 0, setup{fmt.Errorf("there's no service %q, see: iris services", order)}
	}
	return cfg, n - 1, nil
}
