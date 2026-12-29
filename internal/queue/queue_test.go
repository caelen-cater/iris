package queue

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/tmdb"
)

func film(id int) Item { return Item{Kind: tmdb.Movie, TMDB: id, Title: "x"} }

func TestDoneItemsLeave(t *testing.T) {
	q := Queue{t.TempDir()}
	a, _ := q.Add(film(1))
	b, _ := q.Add(film(2))
	if _, err := q.Add(film(1)); !errors.Is(err, ErrQueued) {
		t.Errorf("queued twice: %v", err)
	}
	w, ok, err := q.Work()
	if !ok || err != nil {
		t.Fatal(ok, err)
	}
	now := time.Now()
	it, ok, _ := w.Next(now)
	if !ok || it.ID != a.ID {
		t.Fatalf("got %+v", it)
	}
	if err := q.Remove(a.ID); !errors.Is(err, ErrRunning) {
		t.Errorf("removed while downloading: %v", err)
	}
	w.Finish(a.ID, now, nil, false, nil)
	items, _ := q.Items()
	if len(items) != 1 || items[0].ID != b.ID {
		t.Errorf("left with %+v", items)
	}
}

func TestFailuresRetryThenStop(t *testing.T) {
	q := Queue{t.TempDir()}
	a, _ := q.Add(film(1))
	w, _, _ := q.Work()
	now := time.Now()
	for range len(backoff) + 1 {
		if _, ok, _ := w.Next(now); !ok {
			t.Fatal("not retried")
		}
		w.Finish(a.ID, now, errors.New("nope"), false, nil)
		if _, ok, _ := w.Next(now); ok {
			t.Fatal("retried straight away")
		}
		now = now.Add(25 * time.Hour)
	}
	items, _ := q.Items()
	if items[0].State != Failed || items[0].Error != "nope" {
		t.Errorf("%+v", items[0])
	}
	if _, ok, _ := w.Next(now.Add(1000 * time.Hour)); ok {
		t.Error("kept trying forever")
	}
	q.Retry(a.ID)
	if _, ok, _ := w.Next(now); !ok {
		t.Error("manual retry ignored")
	}
}

func TestOneWorkerAndCrash(t *testing.T) {
	q := Queue{t.TempDir()}
	q.Add(film(1))
	w, _, _ := q.Work()
	w.Next(time.Now())
	if _, ok, err := q.Work(); ok || err != nil {
		t.Errorf("two workers: %v %v", ok, err)
	}
	w.Close() // Crash without finishing
	w, ok, _ := q.Work()
	if !ok {
		t.Fatal("lock not released")
	}
	if _, ok, _ := w.Next(time.Now()); !ok {
		t.Error("item stuck as running")
	}
}

func TestParallelAdds(t *testing.T) {
	q := Queue{t.TempDir()}
	var wg sync.WaitGroup
	for i := range 30 {
		wg.Go(func() { q.Add(film(i)) })
	}
	wg.Wait()
	items, err := q.Items()
	seen := map[int]bool{}
	for _, it := range items {
		seen[it.ID] = true
	}
	if err != nil || len(seen) != 30 {
		t.Errorf("%d of 30 survived, %v", len(seen), err)
	}
}

func TestProfilesQueueSeparately(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	q, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	for i, p := range []string{"", "tv", "tv"} {
		if _, err := q.Add(Item{Kind: tmdb.Movie, TMDB: 1, Profile: p}); (err == nil) != (i < 2) {
			t.Errorf("profile %q: %v", p, err)
		}
	}
}

func TestFinalFailure(t *testing.T) {
	q := Queue{t.TempDir()}
	a, _ := q.Add(film(1))
	w, _, _ := q.Work()
	now := time.Now()
	w.Next(now)
	w.Finish(a.ID, now, errors.New("no 1080p"), true, []string{"720p"})
	if items, _ := q.Items(); items[0].State != Failed || items[0].Error != "no 1080p" || len(items[0].Available) != 1 {
		t.Errorf("%+v", items[0])
	}
	q.Retry(a.ID)
	if items, _ := q.Items(); items[0].State != Waiting || items[0].Available != nil {
		t.Errorf("%+v", items[0])
	}
}
