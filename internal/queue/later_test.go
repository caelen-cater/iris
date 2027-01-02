package queue

import (
	"errors"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/nomdex"
)

func TestLaterDoesNotCountATry(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	q, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Add(Item{Kind: nomdex.Movie, Media: "fake0001"}); err != nil {
		t.Fatal(err)
	}
	w, _, err := q.Work()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	now := time.Now()
	it, _, _ := w.Next(now)
	w.Later(it.ID, now.Add(time.Minute), errors.New("open"))
	items, _ := q.Items()
	if got := items[0]; got.Tries != 0 || got.State != Waiting || got.Error != "open" || !got.RetryAt.After(now) {
		t.Errorf("%+v", got)
	}
}
