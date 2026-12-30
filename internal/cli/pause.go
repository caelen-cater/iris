package cli

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/caelen-cater/iris/internal/queue"
	"github.com/caelen-cater/iris/internal/worker"
)

func (a *app) pause(use, short string, on bool) *cobra.Command {
	return &cobra.Command{Use: use + " [id]...", Short: short,
		RunE: func(_ *cobra.Command, args []string) error {
			q, err := queue.Open()
			if err != nil {
				return err
			}
			if len(args) == 0 {
				return a.pauseAll(q, on)
			}
			var ids []int
			for _, s := range args {
				id, err := strconv.Atoi(s)
				if err != nil {
					return setup{fmt.Errorf("%q isn't a queue ID", s)}
				}
				ids = append(ids, id)
			}
			for _, id := range ids {
				it, changed, err := worker.Pause(q, a.hooks, id, on)
				if err != nil {
					return err
				}
				all, err := q.Paused()
				if err != nil {
					return err
				}
				it = it.Shown(all)
				switch {
				case a.json:
					a.object(it)
				case !changed && on:
					fmt.Fprintf(a.out, "already paused id=%d title=%q\n", id, it.Title)
				case !changed:
					fmt.Fprintf(a.out, "not paused id=%d title=%q\n", id, it.Title)
				default:
					fmt.Fprintf(a.out, "%sd id=%d title=%q\n", use, id, it.Title)
				}
				if all && !on && !a.json {
					fmt.Fprintln(a.out, "the whole queue is paused, carry on with: iris queue resume")
				}
			}
			return nil
		}}
}

func (a *app) pauseAll(q queue.Queue, on bool) error {
	changed, err := worker.PauseAll(q, a.hooks, on)
	if err != nil {
		return err
	}
	if a.json {
		return a.object(map[string]any{"paused": on, "changed": changed})
	}
	switch {
	case !changed && on:
		fmt.Fprintln(a.out, "the queue is already paused")
	case !changed:
		fmt.Fprintln(a.out, "the queue isn't paused")
	case on:
		fmt.Fprintln(a.out, "paused the queue")
	default:
		fmt.Fprintln(a.out, "resumed the queue")
	}
	items, err := q.Items()
	if err != nil || on {
		return err
	}
	for _, it := range items {
		if it.Paused {
			fmt.Fprintf(a.out, "still paused by itself id=%d title=%q\n", it.ID, it.Title)
		}
	}
	return nil
}
