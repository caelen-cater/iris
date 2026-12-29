package job

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/library"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/source"
)

func refuse(code int) error {
	return netx.Refuse(&http.Response{StatusCode: code, Status: http.StatusText(code), Request: &http.Request{URL: &url.URL{Host: "x"}}})
}

func TestChoose(t *testing.T) {
	removed, down := source.ErrNone, []error{errors.New("x: down")}
	for name, c := range map[string]struct {
		have  string // Quality, a space, then anything else
		fail  map[string]error
		want  source.Prefs
		down  []error
		last  string
		tried string
		notes string
		err   string
		final bool
		avail string
	}{
		"highest":        {have: "720p,4k,1080p", tried: "4k"},
		"no 4k":          {have: "720p,1080p", tried: "1080p", notes: "skipped 2160p: it doesn't exist"},
		"no 4k or 1080p": {have: "720p,480p", tried: "720p", notes: "skipped 2160p: it doesn't exist, 1080p: it doesn't exist"},
		"one line each": {have: "4k,1080p,720p", fail: map[string]error{"4k": removed, "1080p": refuse(403)}, tried: "4k 1080p 720p",
			notes: "skipped 2160p: it was removed|skipped 1080p: blocked by x (Forbidden)"},
		"another copy first": {have: "4k a,4k b,1080p", fail: map[string]error{"4k a": removed}, tried: "4k a,4k b"},
		"5 copies at most": {have: "4k 1,4k 2,4k 3,4k 4,4k 5,4k 6,1080p", tried: "4k 1,4k 2,4k 3,4k 4,4k 5,1080p", notes: "skipped 2160p: it was removed",
			fail: map[string]error{"4k 1": removed, "4k 2": removed, "4k 3": removed, "4k 4": removed, "4k 5": removed}},
		"odd qualities":    {have: "1440p,1080p", fail: map[string]error{"1440p": refuse(404)}, tried: "1440p 1080p", notes: "skipped 2160p: it doesn't exist|skipped 1440p: it's gone from x (Not Found)"},
		"unknown is last":  {have: "film,480p", tried: "480p", notes: "skipped 2160p: it doesn't exist, 1080p: it doesn't exist, 720p: it doesn't exist"},
		"only unknown":     {have: "film", tried: "film"},
		"then unknown":     {have: "film,720p", fail: map[string]error{"720p": removed}, tried: "720p film", notes: "skipped 2160p: it doesn't exist, 1080p: it doesn't exist|skipped 720p: it was removed"},
		"audio first":      {have: "4k French,1080p English", want: source.Prefs{Audio: []string{"en"}}, tried: "1080p English", notes: "skipped 2160p: it isn't in your audio languages"},
		"resumes":          {have: "4k,1080p a,1080p b", last: "1080p b", tried: "1080p b", notes: "skipped 2160p: already part way through another"},
		"a service is off": {have: "1080p", down: down, tried: "1080p", notes: "skipped 2160p: it doesn't exist on the services that answered"},
		"nothing worked": {have: "4k,720p", fail: map[string]error{"4k": removed, "720p": refuse(404)}, tried: "4k 720p", final: true,
			notes: "skipped 2160p: it was removed, 1080p: it doesn't exist", err: "nothing worked, 2160p: it was removed, 720p: it's gone from x (Not Found)"},

		"only that one":      {have: "4k,1080p,720p", want: source.Prefs{Height: 1080}, tried: "1080p"},
		"set and missing":    {have: "4k,720p,film", want: source.Prefs{Height: 1080}, final: true, avail: "2160p 720p unknown", err: "can't get 1080p: it doesn't exist, available: 2160p, 720p, unknown"},
		"set and removed":    {have: "4k,1080p a,1080p b", fail: map[string]error{"1080p a": removed, "1080p b": removed}, want: source.Prefs{Height: 1080}, tried: "1080p a,1080p b", final: true, avail: "2160p", err: "can't get 1080p: it was removed, available: 2160p"},
		"set and blocked":    {have: "1080p", fail: map[string]error{"1080p": refuse(403)}, want: source.Prefs{Height: 1080}, tried: "1080p", err: "can't get 1080p: blocked by x (Forbidden), and nothing else is available"},
		"set, a service off": {have: "720p", want: source.Prefs{Height: 1080}, down: down, avail: "720p", err: "can't get 1080p: it doesn't exist on the services that answered, available: 720p"},
		"set and resuming":   {have: "4k,1080p a,1080p b", last: "1080p b", want: source.Prefs{Height: 1080}, tried: "1080p b"},
		"disk problem":       {have: "4k,1080p", fail: map[string]error{"4k": &fs.PathError{Op: "write", Path: "f", Err: errors.New("disk full")}}, tried: "4k", err: "write f: disk full"},
	} {
		var ss []source.Stream
		for _, n := range strings.Split(c.have, ",") {
			ss = append(ss, source.Stream{Name: n})
		}
		var notes, tried []string
		r := &Runner{On: func(e Event) { notes = append(notes, e.Note) }}
		err := r.choose(context.Background(), "x", c.want, ss, c.down, c.last, func(st source.Stream) error {
			tried = append(tried, st.Name)
			return c.fail[st.Name]
		})
		if got := strings.ReplaceAll(strings.Join(tried, " "), ",", " "); got != strings.ReplaceAll(c.tried, ",", " ") {
			t.Errorf("%s: tried %q", name, tried)
		}
		if got := strings.Join(notes, "|"); got != c.notes {
			t.Errorf("%s: said %q", name, got)
		}
		if (err == nil) != (c.err == "") || err != nil && err.Error() != c.err {
			t.Errorf("%s: %v", name, err)
		}
		if err != nil && (Final(Failures{1, []error{err}}) != c.final || strings.Join(Available(err), " ") != c.avail) {
			t.Errorf("%s: final %t, available %v", name, Final(err), Available(err))
		}
	}
}

func TestFinalNeedsAll(t *testing.T) {
	gone := Missing{Want: "1080p", Why: "it was removed"}
	if Final(Failures{2, []error{gone, errors.New("offline")}}) || !Final(Failures{2, []error{gone, gone}}) || Final(nil) {
		t.Error("wrong")
	}
	if a := Available(gone); a == nil || len(a) != 0 || Available(library.ErrNotVideo) != nil || !slices.Equal(a, []string{}) {
		t.Errorf("%v", a)
	}
}

func TestRightLength(t *testing.T) {
	for _, c := range []struct {
		got, want int
		ok        bool
	}{{95, 96, true}, {50, 96, true}, {12, 75, false}, {0, 75, true}, {12, 0, true}, {180, 90, true}} {
		err := rightLength(time.Duration(c.got)*time.Minute, time.Duration(c.want)*time.Minute)
		if (err == nil) != c.ok {
			t.Errorf("%d for %d: %v", c.got, c.want, err)
		}
	}
}
