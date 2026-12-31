package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/doctor"
	"github.com/caelen-cater/iris/internal/remote"
)

func (a *app) mirrors() *cobra.Command {
	c := &cobra.Command{Use: "mirrors", Short: "Show where finished files are sent", Args: cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			cfg, err := a.load()
			if err != nil {
				return err
			}
			rows := [][]string{{"NAME", "TYPE", "WHERE"}}
			for _, m := range cfg.Mirrors {
				where := remote.Address(m, "")
				if a.json {
					a.object(map[string]string{"name": m.Name, "type": m.Type, "where": where})
				}
				rows = append(rows, []string{m.Name, m.Type, where})
			}
			switch {
			case a.json:
			case len(rows) == 1:
				fmt.Fprintln(a.out, "no mirrors, files stay on this computer. Add one with: iris mirrors add <name>")
			default:
				a.table(rows)
			}
			return nil
		}}
	c.AddCommand(
		&cobra.Command{Use: "add <name>", Short: "Send finished files to an SFTP server or S3 bucket, then delete them here", Args: cobra.ExactArgs(1),
			Example: "  iris mirrors add nas\n  iris mirrors add b2", RunE: a.addMirror},
		&cobra.Command{Use: "remove <name>", Short: "Stop sending files to a mirror, the ones already there stay", Args: cobra.ExactArgs(1),
			RunE: func(_ *cobra.Command, args []string) error {
				cfg, err := a.load()
				if err != nil {
					return err
				}
				i := slices.IndexFunc(cfg.Mirrors, func(m config.Mirror) bool { return m.Name == args[0] })
				if i < 0 {
					return setup{fmt.Errorf("there's no mirror called %q, see: iris mirrors", args[0])}
				}
				cfg.Mirrors = slices.Delete(slices.Clone(cfg.Mirrors), i, i+1)
				return cfg.Save()
			}},
	)
	return c
}

func (a *app) addMirror(c *cobra.Command, args []string) error {
	cfg, err := a.load()
	if err != nil {
		return err
	}
	// Find out about a bad name before asking anything
	if err := (&config.Config{Mirrors: cfg.Mirrors}).AddMirror(config.Mirror{Name: args[0], Type: config.S3, Bucket: "x"}); err != nil {
		return setup{err}
	}
	q := asker{out: a.out, in: bufio.NewReader(a.in), tty: a.in == os.Stdin && term.IsTerminal(int(os.Stdin.Fd()))}
	next := cfg
	next.Mirrors = append(slices.Clone(cfg.Mirrors), config.Mirror{Name: args[0], Port: 22})
	m := &next.Mirrors[len(cfg.Mirrors)]
	for m.Type == "" {
		v, err := q.line("Type, sftp or s3", false)
		if err != nil {
			return unfinished(err)
		}
		switch strings.ToLower(v) {
		case config.SFTP:
			m.Type = config.SFTP
		case config.S3:
			m.Type, m.Port = config.S3, 0
		}
	}
	for _, f := range m.Fields() {
		// These are worked out below or almost never needed
		if strings.HasSuffix(f.Key, ".host_key") || strings.HasSuffix(f.Key, ".region") {
			continue
		}
		for {
			v, err := q.line(f.Help, f.Secret)
			if err != nil {
				return unfinished(err)
			}
			if v == "" {
				v = f.Get(next)
			}
			if err = f.Set(&next, v); err == nil {
				break
			}
			fmt.Fprintln(a.out, err)
		}
	}
	// Setting a field makes a new list
	m = &next.Mirrors[len(cfg.Mirrors)]
	p, err := remote.Quick(*m, cfg.Proxy)
	var u remote.UnknownHost
	if errors.As(err, &u) {
		yes, err := q.yes("Its fingerprint is "+u.Fingerprint+", is that right", false)
		if err != nil {
			return unfinished(err)
		}
		if yes {
			m.HostKey = u.Fingerprint
		}
	}
	if p != nil {
		p.Close()
	}
	d, err := a.newDoctor(next)
	if err != nil {
		return err
	}
	r := d.Mirror(c.Context(), *m)
	if c.Context().Err() != nil {
		return c.Context().Err()
	}
	a.result(r)
	if r.State == doctor.Fail {
		keep, err := q.yes("Add it anyway", false)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if !keep {
			return said{errors.New("not added")}
		}
	}
	return next.Save()
}

func unfinished(err error) error {
	if errors.Is(err, io.EOF) {
		return setup{errors.New("stopped before the end, so nothing was added")}
	}
	return err
}
