package job

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/caelen-cater/iris/internal/download"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/source"
	"github.com/caelen-cater/iris/internal/torrent"
)

const (
	// Copies of one quality to try before giving up on it
	copies  = 5
	unknown = "unknown"
)

var usual = []int{2160, 1080, 720, 480}

// Missing is why a file couldn't be downloaded, and the other qualities listed for it
type Missing struct {
	Want      string // Empty for the highest available
	Why       string
	Available []string
	// It could work later, like when a service is down
	maybe bool
}

func (m Missing) Error() string {
	switch {
	case m.Want == "":
		return m.Why
	case len(m.Available) == 0:
		return fmt.Sprintf("can't get %s: %s, and nothing else is available", m.Want, m.Why)
	}
	return fmt.Sprintf("can't get %s: %s, available: %s", m.Want, m.Why, strings.Join(m.Available, ", "))
}

func (m Missing) Is(err error) bool { return err == source.ErrNone }

// Final is true if trying again won't help
func Final(err error) bool {
	var f Failures
	if errors.As(err, &f) {
		return !slices.ContainsFunc(f.Errs, func(e error) bool { return !Final(e) })
	}
	var m Missing
	return errors.As(err, &m) && !m.maybe
}

// Available lists the other qualities there were, nil if that wasn't the problem
func Available(err error) []string {
	var m Missing
	if !errors.As(err, &m) {
		return nil
	}
	return append([]string{}, m.Available...)
}

func label(height int) string {
	if height == 0 {
		return unknown
	}
	return fmt.Sprintf("%dp", height)
}

func heights(ss []source.Stream) []int {
	var out []int
	for _, st := range ss {
		if h := st.Height(); !slices.Contains(out, h) {
			out = append(out, h)
		}
	}
	slices.SortFunc(out, func(a, b int) int { return b - a })
	return out
}

func labels(hs []int, without int) []string {
	out := []string{}
	for _, h := range hs {
		if h != without {
			out = append(out, label(h))
		}
	}
	return out
}

type attempt struct {
	n   int
	why []string
}

// Try streams from the highest quality down, or only the one that was asked for
func (r *Runner) choose(ctx context.Context, name string, want source.Prefs, ss []source.Stream, down []error, last string, fn func(source.Stream) error) error {
	ranked, listed := source.Rank(ss, want), heights(ss)
	absent := "it doesn't exist"
	if len(down) > 0 {
		absent += " on the services that answered"
	}
	if want.Height > 0 {
		ranked = slices.DeleteFunc(ranked, func(st source.Stream) bool { return st.Height() != want.Height })
		if len(ranked) == 0 {
			return Missing{label(want.Height), absent, labels(listed, -1), len(down) > 0}
		}
	}
	// Carry on with an unfinished file first
	resuming := slices.IndexFunc(ranked, func(st source.Stream) bool { return last != "" && streamName(st) == last })
	if resuming >= 0 {
		st := ranked[resuming]
		ranked = slices.Insert(slices.Delete(ranked, resuming, resuming+1), 0, st)
	}

	tried, said := map[int]*attempt{}, map[int]bool{}
	maybe := len(down) > 0
	for i, st := range ranked {
		h := st.Height()
		a := tried[h]
		if a == nil {
			a = &attempt{}
			tried[h] = a
		}
		if a.n == copies {
			continue
		}
		a.n++
		if want.Height == 0 {
			var skipped []string
			all := append(slices.Clone(listed), usual...)
			slices.SortFunc(all, func(a, b int) int { return b - a })
			for _, x := range slices.Compact(all) {
				// Without a quality there's no telling what's higher
				if said[x] || x == h || (h == 0 && tried[x] == nil) || (h > 0 && x < h) {
					continue
				}
				why := absent
				switch {
				case tried[x] != nil:
					why = strings.Join(tried[x].why, " and ")
				case slices.Contains(listed, x) && i == 0 && resuming >= 0:
					why = "already part way through another"
				case slices.Contains(listed, x):
					why = "it isn't in your audio languages"
				}
				said[x] = true
				skipped = append(skipped, label(x)+": "+why)
			}
			if len(skipped) > 0 {
				r.On(Event{Status: Noted, Label: name, Note: "skipped " + strings.Join(skipped, ", "), Available: labels(listed, -1)})
			}
		}
		err := fn(st)
		var disk *fs.PathError
		if err == nil || ctx.Err() != nil || errors.Is(err, ErrPending) || errors.Is(err, ErrAccount) ||
			errors.Is(err, download.ErrStalled) || netx.Offline(err) || errors.As(err, &disk) {
			return err
		}
		var no netx.Refused
		why := err.Error()
		switch {
		case errors.Is(err, source.ErrNone):
			why = "it was removed"
		case errors.As(err, &no) && no.Gone(), errors.Is(err, errWrong), errors.Is(err, errProxy),
			errors.Is(err, torrent.ErrNoVideo), errors.Is(err, torrent.ErrNoEpisode):
		default:
			maybe = true
		}
		if !slices.Contains(a.why, why) {
			a.why = append(a.why, why)
		}
	}
	if want.Height > 0 {
		return Missing{label(want.Height), strings.Join(tried[want.Height].why, " and "), labels(listed, want.Height), maybe}
	}
	var all []string
	for _, h := range listed {
		if a := tried[h]; a != nil {
			all = append(all, label(h)+": "+strings.Join(a.why, " and "))
		}
	}
	return Missing{"", "nothing worked, " + strings.Join(all, ", "), []string{}, maybe}
}

var errWrong = errors.New("it's the wrong video")

// Services sometimes match a trailer or a different film
func rightLength(length, runtime time.Duration) error {
	if length == 0 || runtime == 0 || length >= runtime/2 {
		return nil
	}
	return fmt.Errorf("%w, %d minutes long instead of %d", errWrong, int(length.Round(time.Minute).Minutes()), int(runtime.Minutes()))
}
