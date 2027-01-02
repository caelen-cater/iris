package job

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
	"github.com/caelen-cater/iris/internal/remote/fakes3"
)

func two(t *testing.T, r *Runner) (nas, b2 *fakes3.Server, seen func() []Event) {
	var a, b config.Mirror
	nas, a = fakes3.New(t)
	b2, b = fakes3.New(t)
	a.Name, b.Name, b.Path = "nas", "b2", ""
	r.Cfg.Mirrors = []config.Mirror{a, b}
	var es []Event
	on, err := New(r.Cfg, func(e Event) { es = append(es, e) })
	if err != nil {
		t.Fatal(err)
	}
	r.On = on.On
	return nas, b2, func() []Event { o := es; es = nil; return o }
}

func kept(r *Runner) int {
	all, _ := filepath.Glob(filepath.Join(r.Cfg.DownloadDir, "*", "*", "*", "*"))
	return len(all)
}

func last(es []Event, s Status) (out []Event) {
	for _, e := range es {
		if e.Status == s {
			out = append(out, e)
		}
	}
	return out
}

func TestSendsToEveryMirror(t *testing.T) {
	r, rec := show(t, 3)
	nas, b2, seen := two(t, r)
	ask := Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), Episodes: "1-3"}
	if err := r.Run(t.Context(), ask); err != nil {
		t.Fatal(err)
	}
	const name = "TV Shows/Show [fake0001]/Season 1/Show - S01E02 - x [fake0001].mp4"
	if len(nas.Files) != 3 || len(b2.Files) != 3 || nas.Files["media/"+name] == nil || b2.Files[name] == nil || kept(r) != 0 {
		t.Errorf("%d on nas, %d on b2, %d still here", len(nas.Files), len(b2.Files), kept(r))
	}
	es := seen()
	saved := last(es, Saved)
	if len(saved) != 3 || len(saved[0].Places) != 2 || !strings.HasPrefix(saved[0].Places[0], "s3://films/media/TV Shows/Show [fake0001]/") || !strings.HasPrefix(saved[0].Places[1], "s3://films/TV Shows/Show [fake0001]/") {
		t.Errorf("saved %+v", saved)
	}
	if up := last(es, Uploading); len(up) == 0 || up[0].Mirror != "nas" {
		t.Errorf("uploading %+v", up)
	}
	const season = "TV Shows/Show [fake0001]/Season 1"
	if got := last(es, Fetching); len(got) == 0 || got[0].To != "s3://films/media/"+season+", s3://films/"+season || got[0].From != "127.0.0.1" {
		t.Errorf("fetching %+v", got)
	}
	rec.take()

	// Already there, so nothing to fetch or send
	if err := r.Run(t.Context(), ask); err != nil {
		t.Fatal(err)
	}
	if o, _ := rec.take(); len(o) != 0 || nas.Puts != 3 || b2.Puts != 3 {
		t.Errorf("fetched %v, sent %d and %d", o, nas.Puts, b2.Puts)
	}
	if s := last(seen(), Skipped); len(s) != 3 || s[0].Note != "already on nas and b2" {
		t.Errorf("skipped %+v", s)
	}
}

func TestMirrorDown(t *testing.T) {
	r, rec := show(t, 2)
	nas, b2, seen := two(t, r)
	ask := Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), Episodes: "1-2"}
	b2.Down = true
	err := r.Run(t.Context(), ask)
	if err == nil || !strings.Contains(err.Error(), "couldn't send it to b2") || len(nas.Files) != 2 || kept(r) != 2 {
		t.Errorf("%v, %d on nas, %d still here", err, len(nas.Files), kept(r))
	}
	es := seen()
	if es[0].Status != Noted || !strings.HasPrefix(es[0].Note, "b2: ") || es[0].Label == "" || len(last(es, Saved)) != 0 {
		t.Errorf("%+v", es)
	}
	rec.take()

	// Send what's missing without downloading or sending anything twice
	b2.Down = false
	if err := r.Run(t.Context(), ask); err != nil {
		t.Fatal(err)
	}
	if o, _ := rec.take(); len(o) != 0 || nas.Puts != 2 || len(b2.Files) != 2 || kept(r) != 0 {
		t.Errorf("fetched %v, sent %d again, %d on b2, %d still here", o, nas.Puts-2, len(b2.Files), kept(r))
	}

	// Don't download anything if there's nowhere to send it
	nas.Down, b2.Down = true, true
	if err := r.Run(t.Context(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1)}); err == nil || !strings.Contains(err.Error(), "nas: ") || !strings.Contains(err.Error(), "b2: ") {
		t.Error(err)
	}
	if o, _ := rec.take(); len(o) != 0 {
		t.Errorf("fetched %v", o)
	}
}

func TestMirrorAddedLater(t *testing.T) {
	r, rec := show(t, 2)
	nas, b2, _ := two(t, r)
	all := r.Cfg.Mirrors
	r.Cfg.Mirrors = all[:1]
	ask := Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), Episodes: "1"}
	if err := r.Run(t.Context(), ask); err != nil {
		t.Fatal(err)
	}
	rec.take()
	r.Cfg.Mirrors = all
	if err := r.Run(t.Context(), ask); err != nil {
		t.Fatal(err)
	}
	if o, _ := rec.take(); len(o) != 0 || len(nas.Files) != 1 || len(b2.Files) != 0 {
		t.Errorf("fetched %v again for the new one", o)
	}
}

// Files from before there was a folder for each type
func TestStaysWithTheShow(t *testing.T) {
	const old = "Show [1]/Season 1/Show - S01E01 - x [1].mp4"
	r, rec := show(t, 3)
	p := filepath.Join(r.Cfg.DownloadDir, "Mine", filepath.FromSlash(old))
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("x"), 0o644)
	if err := r.Run(t.Context(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), Episodes: "1-3"}); err != nil {
		t.Fatal(err)
	}
	all, _ := os.ReadDir(filepath.Dir(p))
	if got, _ := rec.take(); len(all) != 3 || len(got) != 2 {
		t.Errorf("%d episodes together, downloaded %v", len(all), got)
	}

	r, _ = show(t, 2)
	_, b2, _ := two(t, r)
	b2.Files[old] = []byte("x")
	if err := r.Run(t.Context(), Request{Kind: nomdex.TV, ID: fakenomdex.ID(1), Episodes: "2"}); err != nil {
		t.Fatal(err)
	}
	if b2.Files["Show [1]/Season 1/Show - S01E02 - x [fake0001].mp4"] == nil {
		t.Errorf("%d files on b2", len(b2.Files))
	}
}
