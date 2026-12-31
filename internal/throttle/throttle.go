package throttle

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// One limit for every download in this process
var Shared = New()

func New() *Limiter { return &Limiter{now: time.Now} }

type Limiter struct {
	mu    sync.Mutex
	now   func() time.Time
	rate  int64
	hours Hours
	next  time.Time
}

// Minutes since midnight, the same start and end means always
type Hours struct{ From, To int }

func (h Hours) in(t time.Time) bool {
	m := t.Hour()*60 + t.Minute()
	switch {
	case h.From == h.To:
		return true
	case h.From < h.To:
		return m >= h.From && m < h.To
	}
	// Runs past midnight
	return m >= h.From || m < h.To
}

func (l *Limiter) Set(rate, hours string) error {
	r, err := ParseRate(rate)
	if err != nil {
		return err
	}
	h, err := ParseHours(hours)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.rate, l.hours = r, h
	return nil
}

func (l *Limiter) current() int64 {
	if l.rate > 0 && l.hours.in(l.now()) {
		return l.rate
	}
	return 0
}

// Rate is the limit right now, 0 for none
func (l *Limiter) Rate() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.current()
}

// Chunk is how much to read at once so the speed stays even
func (l *Limiter) Chunk(most int) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.current(); r > 0 {
		return int(min(int64(most), max(r/8, 1024)))
	}
	return most
}

// Wait until n more bytes fit under the limit
func (l *Limiter) Wait(ctx context.Context, n int) error {
	l.mu.Lock()
	r, now := l.current(), l.now()
	if r == 0 {
		l.next = now
		l.mu.Unlock()
		return nil
	}
	if l.next.Before(now) {
		l.next = now
	}
	l.next = l.next.Add(time.Duration(float64(n) / float64(r) * float64(time.Second)))
	wait := l.next.Sub(now)
	l.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(wait):
		return nil
	}
}

var ratePattern = regexp.MustCompile(`^(\d+(?:\.\d+)?)\s*([A-Za-z]+)(?:/s)?$`)

// Read bytes per second from things like 10MB/s or 80Mbps, 0 for no limit
func ParseRate(s string) (int64, error) {
	if s = strings.TrimSpace(s); s == "" {
		return 0, nil
	}
	bad := fmt.Errorf("speed %q should look like 10MB/s or 80Mbps", s)
	m := ratePattern.FindStringSubmatch(s)
	if m == nil {
		return 0, bad
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, bad
	}
	unit := map[string]float64{
		"kb": 1e3, "mb": 1e6, "gb": 1e9, "kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30,
		"kbps": 125, "mbps": 125e3, "gbps": 125e6, "kbit": 125, "mbit": 125e3, "gbit": 125e6,
	}[strings.ToLower(m[2])]
	if unit == 0 {
		return 0, bad
	}
	r := int64(n * unit)
	if r < 10_000 {
		return 0, errors.New("speed can't be under 10KB/s")
	}
	return r, nil
}

func ParseHours(s string) (Hours, error) {
	if s = strings.TrimSpace(s); s == "" {
		return Hours{}, nil
	}
	bad := fmt.Errorf("hours %q should look like 08:00-23:00", s)
	a, b, ok := strings.Cut(s, "-")
	from, err1 := time.Parse("15:04", strings.TrimSpace(a))
	to, err2 := time.Parse("15:04", strings.TrimSpace(b))
	if !ok || err1 != nil || err2 != nil || from.Equal(to) {
		return Hours{}, bad
	}
	return Hours{from.Hour()*60 + from.Minute(), to.Hour()*60 + to.Minute()}, nil
}
