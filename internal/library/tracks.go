package library

import (
	"bytes"
	"os"
	"regexp"
)

// Types of track, numbered like they are in Matroska
const (
	audio = 2
	subs  = 17
)

// Most that gets read or moved around at once
const roomy = 16 << 20

type track struct {
	kind int
	lang string
	// Lower is more likely to be the main one
	rank int
	on   bool
}

var (
	spoken = regexp.MustCompile(`(?i)\b(commentary|comments?|descri(ption|ptive|bed)|narrat(ion|ed))\b`)
	partly = regexp.MustCompile(`(?i)\b(forced|signs?|songs?)\b`)
	whole  = regexp.MustCompile(`(?i)\b(full|dialog(ue)?)\b`)
	deaf   = regexp.MustCompile(`(?i)\b(sdh|cc|hearing)\b`)
)

func rank(name string) int {
	switch {
	case spoken.MatchString(name):
		return 3
	case partly.MatchString(name) && !whole.MatchString(name):
		return 2
	case deaf.MatchString(name):
		return 1
	}
	return 0
}

// Prefer makes a video play in the first wanted language it has, ready is false until enough has downloaded
func Prefer(path string, have int64, wantAudio, wantSubs []string) (ready bool, err error) {
	want := map[int][]string{audio: wantAudio, subs: wantSubs}
	if len(wantAudio)+len(wantSubs) == 0 {
		return true, nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return true, err
	}
	defer f.Close()
	head := make([]byte, 8)
	if _, err := f.ReadAt(head, 0); err != nil {
		return false, nil
	}
	var changed bool
	switch {
	case bytes.HasPrefix(head, ebml):
		ready, changed, err = preferMKV(f, have, want)
	case string(head[4:]) == "ftyp":
		ready, changed, err = preferMP4(f, have, want)
	default:
		return true, nil
	}
	if changed && err == nil {
		err = f.Sync()
	}
	return ready, err
}

// Work out which tracks should be on by default, leaving a type alone if none are wanted
func choose(ts []track, want map[int][]string) (on []bool, changed bool) {
	on = make([]bool, len(ts))
	for i, t := range ts {
		on[i] = t.on
	}
	for kind, langs := range want {
		best := pick(ts, kind, langs)
		for i, t := range ts {
			if best >= 0 && t.kind == kind {
				on[i] = i == best
				changed = changed || on[i] != t.on
			}
		}
	}
	return on, changed
}

func pick(ts []track, kind int, langs []string) int {
	best := -1
	for _, l := range langs {
		for i, t := range ts {
			if t.kind != kind || t.lang != l {
				continue
			}
			if best < 0 || t.rank < ts[best].rank || t.rank == ts[best].rank && t.on && !ts[best].on {
				best = i
			}
		}
		if best >= 0 {
			break
		}
	}
	return best
}
