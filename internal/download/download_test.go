package download

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func mp4(n int) []byte {
	b := []byte("\x00\x00\x00\x10ftypisom\x00\x00\x00\x00\x00\x00\x00\x08moov")
	b = binary.BigEndian.AppendUint32(b, uint32(n+8))
	b = append(b, "mdat"...)
	for i := range n {
		b = append(b, byte(i*7))
	}
	return b
}

func getter(s *httptest.Server) Getter {
	return Getter{HTTP: s.Client(), Wait: time.Millisecond, MaxWait: 5 * time.Millisecond, Stall: 200 * time.Millisecond, Patience: 5 * time.Second}
}

func left(t *testing.T, dir string) (names []string) {
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range es {
		names = append(names, e.Name())
	}
	return
}

func TestResumesDroppedConnection(t *testing.T) {
	file := mp4(1 << 20)
	var ranges []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		if len(ranges) == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(file)))
			w.Write(file[:len(file)/2])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(file))
	}))
	defer s.Close()
	dir := t.TempDir()
	var last int64
	p, err := getter(s).Fetch(context.Background(), s.URL, filepath.Join(dir, "a"), Options{Progress: func(_ string, done, _ int64) { last = done }})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(p)
	if !bytes.Equal(got, file) || last != int64(len(file)) {
		t.Error("file came out wrong")
	}
	if len(ranges) != 2 || ranges[1] == "" || ranges[1] == "bytes=0-" {
		t.Errorf("started over: %q", ranges)
	}
	if err := Move(filepath.Join(dir, "a"), "", filepath.Join(dir, "Film.mp4")); err != nil {
		t.Error(err)
	}
	if l := left(t, dir); len(l) != 1 || l[0] != "Film.mp4" {
		t.Errorf("left behind %v", l)
	}
}

func TestStallThenCancelKeepsPart(t *testing.T) {
	file := mp4(1 << 20)
	hits := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if hits == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(file)))
			w.Write(file[:1000])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(file))
	}))
	defer s.Close()
	g := getter(s)
	g.Patience = 0
	base := filepath.Join(t.TempDir(), "a")
	if _, err := g.Fetch(context.Background(), s.URL, base, Options{}); !errors.Is(err, ErrStalled) {
		t.Fatalf("stall: %v", err)
	}
	p, err := g.Fetch(context.Background(), s.URL, base, Options{})
	got, _ := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, file) {
		t.Errorf("second run: %v", err)
	}
}

func TestDifferentFileStartsOver(t *testing.T) {
	file := mp4(5000)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(file))
	}))
	defer s.Close()
	base := filepath.Join(t.TempDir(), "a")
	os.WriteFile(base+".mkv", []byte("something else"), 0o644)
	meta{Size: 9999, Ext: ".mkv"}.write(base)
	p, err := getter(s).Fetch(context.Background(), s.URL, base, Options{})
	got, _ := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, file) {
		t.Errorf("mixed two files: %v", err)
	}
	if l := left(t, filepath.Dir(base)); len(l) != 2 {
		t.Errorf("old file left behind: %v", l)
	}
}

func TestBadDownloadsLeaveNothing(t *testing.T) {
	for name, h := range map[string]http.HandlerFunc{
		"web page": func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("<html>sorry</html>")) },
		"not video": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "video/mp4")
			w.Write([]byte(strings.Repeat("sorry", 1000)))
		},
		"cut short": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "video/mp4")
			w.Write(mp4(5000)[:3000])
		},
		"refused": func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) },
	} {
		s := httptest.NewServer(h)
		dir := t.TempDir()
		_, err := getter(s).Fetch(context.Background(), s.URL+"/SECRET", filepath.Join(dir, "a"), Options{})
		s.Close()
		if err == nil || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: %v", name, err)
		}
		if l := left(t, dir); len(l) != 0 {
			t.Errorf("%s left %v", name, l)
		}
	}
}

type flaky struct {
	http.RoundTripper
	down func() bool
}

func (f flaky) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.down() {
		return nil, &net.OpError{Op: "dial", Err: errors.New("network is unreachable")}
	}
	return f.RoundTripper.RoundTrip(r)
}

func TestSitsOutAnOutage(t *testing.T) {
	file := mp4(1 << 20)
	var ranges []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		if len(ranges) == 1 {
			w.Header().Set("Content-Length", strconv.Itoa(len(file)))
			w.Write(file[:len(file)/2])
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(file))
	}))
	defer s.Close()
	tries, waits := 0, 0
	g := getter(s)
	g.HTTP = &http.Client{Transport: flaky{http.DefaultTransport, func() bool { tries++; return tries > 1 && tries < 40 }}}
	p, err := g.Fetch(context.Background(), s.URL, filepath.Join(t.TempDir(), "a"), Options{Waiting: func(error) { waits++ }})
	got, _ := os.ReadFile(p)
	if err != nil || !bytes.Equal(got, file) || waits < 38 {
		t.Errorf("after %d waits: %v", waits, err)
	}
	if len(ranges) != 2 || ranges[1] == "" {
		t.Errorf("started over: %q", ranges)
	}
}

func TestGivesUpEventually(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Always drop at the same point
		w.Header().Set("Content-Length", "100000")
		w.Write(mp4(5000)[:1000])
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer s.Close()
	g := getter(s)
	g.Patience = 100 * time.Millisecond
	start := time.Now()
	if _, err := g.Fetch(context.Background(), s.URL, filepath.Join(t.TempDir(), "a"), Options{}); err == nil || time.Since(start) > 3*time.Second {
		t.Errorf("%v after %v", err, time.Since(start))
	}
}

func TestOpensWhileDownloading(t *testing.T) {
	file := mp4(1 << 20)
	half := make(chan bool)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(file)))
		w.Write(file[:len(file)/2])
		w.(http.Flusher).Flush()
		<-half
		w.Write(file[len(file)/2:])
	}))
	defer s.Close()
	base := filepath.Join(t.TempDir(), "Film [1]")
	looked := false
	_, err := getter(s).Fetch(context.Background(), s.URL, base, Options{Progress: func(p string, done, _ int64) {
		if done != int64(len(file)/2) {
			return
		}
		// Everything so far should be there in order
		got, err := os.ReadFile(p)
		if err != nil || p != base+".mp4" || !bytes.Equal(got, file[:done]) {
			t.Errorf("%s has %d of %d bytes, %v", p, len(got), done, err)
		}
		looked = true
		close(half)
	}})
	if err != nil || !looked {
		t.Errorf("%v %t", err, looked)
	}
}

func TestOnlyResumesTheSameRequest(t *testing.T) {
	file := mp4(5000)
	var ranges []string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ranges = append(ranges, r.Header.Get("Range"))
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(file))
	}))
	defer s.Close()
	base := filepath.Join(t.TempDir(), "a")
	for _, want := range []string{"1080p", "4k"} {
		os.WriteFile(base+".mp4", file[:2000], 0o644)
		meta{Size: int64(len(file)), Ext: ".mp4", For: "1080p", Stream: "x"}.write(base)
		if _, err := getter(s).Fetch(context.Background(), s.URL, base, Options{For: want}); err != nil {
			t.Fatal(err)
		}
	}
	if ranges[0] != "bytes=2000-" || ranges[1] != "" {
		t.Errorf("%q", ranges)
	}
}

func TestMove(t *testing.T) {
	dir := t.TempDir()
	base, to := filepath.Join(dir, "a"), filepath.Join(dir, "library", "b.mkv")
	os.WriteFile(base+".mkv", make([]byte, 100), 0o644)
	for m, want := range map[meta]bool{
		{Size: 100, Ext: ".mkv"}:                        false,
		{Size: 120, Ext: ".mkv", Done: true}:            false,
		{Size: 100, Ext: ".mkv", Done: true, For: "4k"}: false,
	} {
		m.write(base)
		if err := Move(base, "", to); (err == nil) != want {
			t.Errorf("%+v: %v", m, err)
		}
	}
	meta{Size: 100, Ext: ".mkv", Done: true}.write(base)
	if err := Move(base, "", to); err != nil {
		t.Fatal(err)
	}
	if l := left(t, dir); len(l) != 1 {
		t.Errorf("left %v", l)
	}
	// Copying between drives ends the same way
	if err := carry(to, base+".mkv"); err != nil {
		t.Fatal(err)
	}
	if l := left(t, filepath.Dir(to)); len(l) != 0 {
		t.Errorf("left %v", l)
	}
}
