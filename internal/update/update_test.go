package update

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type fake struct {
	tag, body, sums, asset, list string
	size, status, hits           int
}

func setup(t *testing.T) (Client, *fake) {
	if runtime.GOOS == "windows" {
		t.Skip("uses shell scripts as programs")
	}
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	f := &fake{tag: "v2.1.0", asset: "iris-" + runtime.GOOS + "-" + runtime.GOARCH, list: "checksums.txt", status: 200}
	f.program("2.1.0")
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/file" {
			w.Write([]byte(f.body))
			return
		}
		if r.URL.Path == "/sums" {
			w.Write([]byte(f.sums))
			return
		}
		f.hits++
		w.WriteHeader(f.status)
		fmt.Fprintf(w, `{"tag_name":%q,"assets":[{"name":"iris-plan9-mips","size":1},{"name":%q,"size":%d,"browser_download_url":"%s/file"},{"name":%q,"size":9,"browser_download_url":"%s/sums"}]}`,
			f.tag, f.asset, f.size, s.URL, f.list, s.URL)
	}))
	t.Cleanup(s.Close)
	exe := filepath.Join(t.TempDir(), "iris")
	if err := os.WriteFile(exe, []byte("old"), 0o750); err != nil {
		t.Fatal(err)
	}
	return Client{Base: s.URL, HTTP: s.Client(), Exe: exe}, f
}

func (f *fake) program(version string) {
	f.body = "#!/bin/sh\necho iris version " + version + "\n"
	f.size = len(f.body)
	f.sums = fmt.Sprintf("%064d  iris-plan9-mips\n%x  iris-%s-%s\n", 0, sha256.Sum256([]byte(f.body)), runtime.GOOS, runtime.GOARCH)
}

func TestUpdate(t *testing.T) {
	for _, tag := range []string{"v2.1.0", "2.1.0"} {
		c, f := setup(t)
		f.tag = tag
		// Follow a link to the real program
		real := c.Exe
		c.Exe = filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(real, c.Exe); err != nil {
			t.Fatal(err)
		}
		got, updated, err := c.Update(context.Background(), "2.0.0")
		if err != nil || !updated || got != "2.1.0" {
			t.Fatalf("%s: %s %t %v", tag, got, updated, err)
		}
		b, _ := os.ReadFile(real)
		st, _ := os.Stat(real)
		if string(b) != f.body || st.Mode().Perm() != 0o750 {
			t.Errorf("%s: %v %q", tag, st.Mode(), b)
		}
		if l, _ := os.Lstat(c.Exe); l.Mode()&os.ModeSymlink == 0 {
			t.Error("link was replaced")
		}
	}
}

func TestKeepsOldVersion(t *testing.T) {
	for name, c := range map[string]struct {
		change  func(*fake)
		current string
		want    string
	}{
		"same version":  {func(*fake) {}, "2.1.0", ""},
		"older release": {func(*fake) {}, "2.10.0", ""},
		"damaged":       {func(f *fake) { f.body = strings.Replace(f.body, "echo", "ecko", 1) }, "2.0.0", "doesn't match its published checksum"},
		"cut short":     {func(f *fake) { f.body = f.body[:10] }, "2.0.0", "doesn't match its published checksum"},
		"no checksums":  {func(f *fake) { f.list = "readme.txt" }, "2.0.0", "has no checksums.txt"},
		"not listed":    {func(f *fake) { f.sums = f.sums[:80] }, "2.0.0", "doesn't list iris-"},
		"empty list":    {func(f *fake) { f.sums = "" }, "2.0.0", "doesn't list iris-"},
		"wrong version": {func(f *fake) { f.program("2.0.0") }, "2.0.0", "nothing was changed"},
		"doesn't run":   {func(f *fake) { f.program("2.1.0\nexit 1") }, "2.0.0", "doesn't run"},
		"no build":      {func(f *fake) { f.asset = "notes.txt" }, "2.0.0", "no build for"},
		"odd tag":       {func(f *fake) { f.tag = "nightly" }, "2.0.0", "isn't a version"},
		"no releases":   {func(f *fake) { f.status = 404 }, "2.0.0", ErrNone.Error()},
		"rate limited":  {func(f *fake) { f.status = 403 }, "2.0.0", "blocked by"},
	} {
		cl, f := setup(t)
		c.change(f)
		_, updated, err := cl.Update(context.Background(), c.current)
		if updated || (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %t %v", name, updated, err)
		}
		if b, _ := os.ReadFile(cl.Exe); string(b) != "old" {
			t.Errorf("%s: program changed", name)
		}
		if es, _ := os.ReadDir(filepath.Dir(cl.Exe)); len(es) != 1 {
			t.Errorf("%s: left files behind", name)
		}
	}
}

func TestReadOnlyFolder(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	c, _ := setup(t)
	d := filepath.Dir(c.Exe)
	os.Chmod(d, 0o500)
	defer os.Chmod(d, 0o700)
	if _, _, err := c.Update(context.Background(), "2.0.0"); err == nil || !strings.Contains(err.Error(), "sudo "+c.Exe) {
		t.Error(err)
	}
}

func TestCheckOnceADay(t *testing.T) {
	c, f := setup(t)
	for range 3 {
		if v := c.Check(context.Background(), "2.0.0"); v != "2.1.0" {
			t.Errorf("got %q", v)
		}
	}
	if v := c.Check(context.Background(), "2.1.0"); v != "" || f.hits != 1 {
		t.Errorf("%q after %d requests", v, f.hits)
	}
	if v := c.Check(context.Background(), "dev"); v != "" {
		t.Errorf("own build told about %s", v)
	}
}

func TestCheckFailing(t *testing.T) {
	c, f := setup(t)
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	c.Check(gone, "2.0.0")
	f.status = 500
	c.Check(context.Background(), "2.0.0")
	c.Check(context.Background(), "2.0.0")
	if f.hits != 1 {
		t.Errorf("%d requests, stopping early shouldn't count and a failure should", f.hits)
	}
}

func TestReplaced(t *testing.T) {
	c, _ := setup(t)
	time.AfterFunc(30*time.Millisecond, func() {
		if _, _, err := c.Update(context.Background(), "2.0.0"); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !Replaced(ctx, c.Exe, 5*time.Millisecond) {
		t.Error("missed the change")
	}
	ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if Replaced(ctx, c.Exe, 5*time.Millisecond) || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Error("nothing changed")
	}
}
