package throttle

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	for in, want := range map[string]int64{
		"": 0, "10MB/s": 10_000_000, "1.5 MiB/s": 1_572_864, "80Mbps": 10_000_000, "500kb": 500_000,
		"fast": -1, "10": -1, "1KB/s": -1, "10MB/h": -1,
	} {
		got, err := ParseRate(in)
		if (want < 0) != (err != nil) || (want >= 0 && got != want) {
			t.Errorf("%q: %d %v", in, got, err)
		}
	}
	for _, in := range []string{"8-23", "08:00", "25:00-26:00", "08:00-08:00"} {
		if _, err := ParseHours(in); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
}

func TestHours(t *testing.T) {
	at := func(h, m int) time.Time { return time.Date(2026, 1, 1, h, m, 0, 0, time.Local) }
	day, _ := ParseHours("08:00-23:00")
	night, _ := ParseHours("22:30-06:00")
	for _, c := range []struct {
		h    Hours
		t    time.Time
		want bool
	}{
		{day, at(8, 0), true}, {day, at(22, 59), true}, {day, at(23, 0), false}, {day, at(3, 0), false},
		{night, at(22, 30), true}, {night, at(2, 0), true}, {night, at(6, 0), false}, {night, at(12, 0), false},
		{Hours{}, at(12, 0), true},
	} {
		if c.h.in(c.t) != c.want {
			t.Errorf("%v at %s", c.h, c.t.Format("15:04"))
		}
	}
}

func TestSharedBetweenDownloads(t *testing.T) {
	l := &Limiter{now: time.Now}
	l.Set("1MB/s", "")
	start := time.Now()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 5 {
				l.Wait(context.Background(), 25_000)
			}
		})
	}
	wg.Wait()
	if d := time.Since(start); d < 450*time.Millisecond || d > 900*time.Millisecond {
		t.Errorf("500KB at 1MB/s took %v", d)
	}
}

func TestOutsideHours(t *testing.T) {
	noon := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
	l := &Limiter{now: func() time.Time { return noon }}
	l.Set("10KB/s", "22:00-06:00")
	start := time.Now()
	l.Wait(context.Background(), 10_000_000)
	if time.Since(start) > 100*time.Millisecond || l.Chunk(1000) != 1000 {
		t.Error("limited outside its hours")
	}
}
