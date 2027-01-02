package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
	"github.com/caelen-cater/iris/internal/queue"
)

func left(t *testing.T, dir string) (out []string) {
	t.Helper()
	fs, _ := os.ReadDir(filepath.Join(filepath.Dir(dir), "Downloading"))
	for _, f := range fs {
		if f.Name() != ".ignore" {
			out = append(out, f.Name())
		}
	}
	return out
}

func TestCancelWhileDownloading(t *testing.T) {
	w, dir, fast, log := slow(t)
	one, _ := w.Queue.Add(queue.Item{Kind: nomdex.Movie, Media: fakenomdex.ID(1), Title: "Film 1 (1960)"})
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx, false); close(done) }()
	until(t, "writing down the file", func() bool {
		items, _ := w.Queue.Items()
		return len(items) == 1 && len(items[0].Files) == 1 && items[0].Files[0].Size > 0
	})
	items, _ := w.Queue.Items()
	f := items[0].Files[0]
	if f.Quality != "1080p" || f.From != "127.0.0.1" || f.To != filepath.Join(dir, "Movies", "Film 1 (1960) [fake0001]") || !strings.Contains(f.Path, "Downloading") {
		t.Errorf("%+v", f)
	}
	until(t, "showing where it's from", func() bool {
		s, up := Current()
		return up && len(s.Active) == 1 && s.Active[0].From == f.From && s.Active[0].To == f.To
	})
	if err := Cancel(w.Queue, one.ID); err != nil {
		t.Fatal(err)
	}
	if items, _ := w.Queue.Items(); len(items) != 0 {
		t.Errorf("%+v", items)
	}
	if fs := left(t, dir); len(fs) != 0 {
		t.Errorf("left %q", fs)
	}
	// The worker carries on with other things, and can get the same one again
	close(fast)
	w.Queue.Add(queue.Item{Kind: nomdex.Movie, Media: fakenomdex.ID(1), Title: "Film 1 (1960)"})
	until(t, "downloading it again", func() bool {
		items, _ := w.Queue.Items()
		return len(items) == 0
	})
	stop()
	<-done
	if _, err := os.Stat(filepath.Join(dir, "Movies", "Film 1 (1960) [fake0001]", "Film 1 (1960) [fake0001].mp4")); err != nil {
		t.Error(err)
	}
	if s := log(); strings.Contains(s, "paused") || strings.Count(s, "finished Film") != 1 {
		t.Error(s)
	}
}

func TestCancelPaused(t *testing.T) {
	w, dir, _, _ := slow(t)
	one, _ := w.Queue.Add(queue.Item{Kind: nomdex.Movie, Media: fakenomdex.ID(1), Title: "Film 1"})
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx, false); close(done) }()
	until(t, "writing down the file", func() bool {
		items, _ := w.Queue.Items()
		return len(items[0].Files) == 1
	})
	w.Queue.Pause(one.ID)
	until(t, "stopping", func() bool {
		items, _ := w.Queue.Items()
		return items[0].State == queue.Waiting
	})
	if len(left(t, dir)) != 2 {
		t.Errorf("%q", left(t, dir))
	}
	// Still works with nothing running
	stop()
	<-done
	if err := Cancel(w.Queue, one.ID); err != nil {
		t.Fatal(err)
	}
	if fs := left(t, dir); len(fs) != 0 {
		t.Errorf("left %q", fs)
	}
	if err := Cancel(w.Queue, one.ID); err == nil {
		t.Error("cancelled twice")
	}
}

func TestCancelKeepsOthers(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	q, err := queue.Open()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := func(name string) string {
		p := filepath.Join(dir, name+" [fake0002].mkv")
		os.WriteFile(p, []byte("x"), 0o644)
		os.WriteFile(filepath.Join(dir, "."+name+" [fake0002].json"), []byte(`{"size":9,"ext":".mkv"}`), 0o644)
		return p
	}
	a, _ := q.Add(queue.Item{Kind: nomdex.TV, Media: fakenomdex.ID(2), Title: "Show", Seasons: "1"})
	b, _ := q.Add(queue.Item{Kind: nomdex.TV, Media: fakenomdex.ID(2), Title: "Show"})
	h, _, err := q.Work()
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	mine, both, other := file("Show - S01E01 - A"), file("Show - S01E02 - B"), file("Show - S02E01 - C")
	h.Keep(a.ID, queue.File{Label: "A", Path: mine})
	h.Keep(a.ID, queue.File{Label: "B", Path: both})
	h.Keep(a.ID, queue.File{Label: "D", Path: filepath.Join(dir, "gone [fake0002].mkv")})
	h.Keep(b.ID, queue.File{Label: "B", Path: both})
	h.Keep(b.ID, queue.File{Label: "C", Path: other})
	if err := Cancel(q, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mine); err == nil {
		t.Error("kept the cancelled one")
	}
	for _, p := range []string{both, other} {
		if _, err := os.Stat(p); err != nil {
			t.Error(err)
		}
	}
	if fs, _ := os.ReadDir(dir); len(fs) != 4 {
		t.Errorf("%v", fs)
	}
}

func TestCancelTooSlow(t *testing.T) {
	defer func(d time.Duration) { patience = d }(patience)
	patience = 200 * time.Millisecond
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	q, _ := queue.Open()
	it, _ := q.Add(queue.Item{Kind: nomdex.Movie, Media: fakenomdex.ID(1), Title: "Film"})
	h, _, err := q.Work()
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	h.Next(time.Now())
	(&board{}).problem(nil)
	if err := Cancel(q, it.ID); err == nil || !strings.Contains(err.Error(), "only paused") {
		t.Error(err)
	}
	if items, _ := q.Items(); len(items) != 1 || !items[0].Paused {
		t.Errorf("%+v", items)
	}
}
