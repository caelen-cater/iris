package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/update"
)

var errReplaced = errors.New("Iris was updated, start the worker again")

func (a *app) update(version string) *cobra.Command {
	var check bool
	c := &cobra.Command{
		Use: "update", Short: "Get the latest version of Iris", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			// Carry on without a readable config, the update might be what fixes it
			cfg, _ := config.Load()
			u, err := a.updates(cfg.Proxy)
			if err != nil {
				return err
			}
			var latest string
			var updated bool
			if check {
				var r update.Release
				r, err = u.Latest(c.Context())
				latest = r.Version
			} else {
				latest, updated, err = u.Update(c.Context(), version)
			}
			if err != nil {
				return err
			}
			switch {
			case a.json:
				return a.object(map[string]any{"current": version, "latest": latest, "newer": update.Newer(latest, version), "updated": updated})
			case updated:
				fmt.Fprintf(a.out, "updated from %s to %s\n", version, latest)
			case update.Newer(latest, version):
				fmt.Fprintf(a.out, "%s is out, you have %s, run: iris update\n", latest, version)
			default:
				fmt.Fprintf(a.out, "%s is the latest version\n", version)
			}
			return nil
		},
	}
	c.Flags().BoolVar(&check, "check", false, "only say if there's a newer version")
	return c
}

// Look for an update while a command runs, then mention it at the end
func (a *app) tip(ctx context.Context, version string, to io.Writer) func() {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	found := make(chan string, 1)
	go func() {
		defer cancel()
		cfg, err := config.Load()
		if err != nil {
			found <- ""
			return
		}
		u, err := a.updates(cfg.Proxy)
		if err != nil {
			found <- ""
			return
		}
		found <- u.Check(ctx, version)
	}()
	return func() {
		if v := <-found; v != "" {
			fmt.Fprintf(to, "\nIris %s is out, you have %s, run: iris update\n", v, version)
		}
	}
}
