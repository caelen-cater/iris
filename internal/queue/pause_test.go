package queue

import (
	"errors"
	"slices"
	"testing"
	"time"
)

func TestPauseOne(t *testing.T) {
	q := Queue{t.TempDir()}
	a, _ := q.Add(film(1))
	b, _ := q.Add(film(2))
	w, _, _ := q.Work()
	now := time.Now()
	if _, changed, err := q.Pause(a.ID); !changed || err != nil {
		t.Error(changed, err)
	}
	if _, changed, _ := q.Pause(a.ID); changed {
		t.Error("paused twice")
	}
	if it, ok, _ := w.Next(now); !ok || it.ID != b.ID {
		t.Errorf("started %+v", it)
	}
	if err := q.Retry(a.ID); !errors.Is(err, ErrPaused) {
		t.Error(err)
	}
	if err := q.Remove(b.ID); !errors.Is(err, ErrRunning) {
		t.Error(err)
	}
	// Paused while running, then resumed before the worker noticed
	q.Pause(b.ID)
	if ids, _ := w.Stopped([]int{a.ID, b.ID}); !slices.Equal(ids, []int{a.ID, b.ID}) {
		t.Error(ids)
	}
	q.Resume(b.ID)
	if ids, _ := w.Stopped([]int{b.ID}); len(ids) != 0 {
		t.Error(ids)
	}
	if _, ok, _ := w.Next(now); ok {
		t.Error("started something twice")
	}
	// Resumed while it was still stopping
	w.PutBack(b.ID)
	if it, ok, _ := w.Next(now); !ok || it.ID != b.ID || !it.Quiet {
		t.Errorf("%+v", it)
	}
	if items, _ := q.Items(); items[1].Quiet {
		t.Error("stays quiet forever")
	}
	// A crash keeps it paused
	q.Pause(b.ID)
	w.Close()
	w, _, _ = q.Work()
	if _, ok, _ := w.Next(now); ok {
		t.Error("forgot it was paused")
	}
	if err := q.Remove(b.ID); err != nil {
		t.Error(err)
	}
	if ids, _ := w.Stopped([]int{b.ID}); len(ids) != 1 {
		t.Error("carries on after being removed")
	}
	if _, _, err := q.Pause(99); !errors.Is(err, ErrMissing) {
		t.Error(err)
	}
}

func TestPauseAll(t *testing.T) {
	q := Queue{t.TempDir()}
	a, _ := q.Add(film(1))
	q.Pause(a.ID)
	w, _, _ := q.Work()
	if changed, err := q.PauseAll(); !changed || err != nil {
		t.Error(changed, err)
	}
	b, _ := q.Add(film(2))
	if _, ok, _ := w.Next(time.Now()); ok || b.Status(true) != Held {
		t.Error("started while paused")
	}
	q.ResumeAll()
	if changed, _ := q.ResumeAll(); changed {
		t.Error("resumed twice")
	}
	if it, ok, _ := w.Next(time.Now()); !ok || it.ID != b.ID {
		t.Errorf("%+v", it)
	}
	w.Finish(b.ID, time.Now(), errors.New("no"), true, nil)
	if _, _, err := q.Pause(b.ID); !errors.Is(err, ErrFailed) {
		t.Error(err)
	}
}
