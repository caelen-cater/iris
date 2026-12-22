package cli

import (
	"fmt"

	"github.com/spf13/cobra"
)

func (a *app) profiles() *cobra.Command {
	c := &cobra.Command{Use: "profiles", Short: "Show your saved sets of settings", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cfg, err := a.load()
			if err != nil {
				return err
			}
			rows := [][]string{{"PROFILE", "SETTINGS"}}
			for _, n := range cfg.ProfileNames() {
				if a.json {
					a.object(map[string]any{"name": n, "settings": cfg.Profiles[n]})
				}
				rows = append(rows, []string{n, cfg.Describe(n)})
			}
			switch {
			case a.json:
			case len(rows) == 1:
				fmt.Fprintln(a.out, "no profiles yet, make one with: iris config set quality 1080p --profile laptop")
			default:
				a.table(rows)
			}
			return nil
		}}
	c.AddCommand(&cobra.Command{Use: "remove <name>", Short: "Delete a profile", Args: cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			cfg, err := a.load()
			if err != nil {
				return err
			}
			if _, err := cfg.With(args[0]); err != nil {
				return setup{err}
			}
			delete(cfg.Profiles, args[0])
			return cfg.Save()
		}})
	return c
}
