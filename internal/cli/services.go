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
			rows := [][]string{{"ORDER", "SERVICE"}}
			for i, s := range cfg.Services {
				if a.json {
					a.object(map[string]any{"order": i + 1, "service": config.ServiceName(s)})
				}
				rows = append(rows, []string{strconv.Itoa(i + 1), config.ServiceName(s)})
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
			if slices.Contains(cfg.Services, u) {
				return setup{fmt.Errorf("%s is already added", config.ServiceName(u))}
			}
			all := append(slices.Clone(cfg.Services), u)
			if first {
				all = append([]string{u}, cfg.Services...)
			}
			f, err := config.FindField("services")
			if err != nil {
				return err
			}
			if err := f.Set(&cfg, strings.Join(all, " ")); err != nil {
				return setup{err}
			}
			if len(cfg.Services) != len(all) {
				return setup{errors.New("add one URL at a time")}
			}
			if err := cfg.Save(); err != nil {
				return err
			}
			test := cfg
			test.Services = []string{u}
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
	c.AddCommand(add, &cobra.Command{Use: "remove <order>", Short: "Remove one by its number in the list", Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			cfg, err := a.load()
			if err != nil {
				return err
			}
			n, err := strconv.Atoi(args[0])
			if err != nil || n < 1 || n > len(cfg.Services) {
				return setup{fmt.Errorf("there's no service %q, see: iris services", args[0])}
			}
			cfg.Services = slices.Delete(slices.Clone(cfg.Services), n-1, n)
			return cfg.Save()
		}})
	return c
}
