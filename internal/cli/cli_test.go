package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/doctor"
	"github.com/caelen-cater/iris/internal/job"
	"github.com/caelen-cater/iris/internal/netx/fakeproxy"
	"github.com/caelen-cater/iris/internal/nomdex/fakenomdex"
	"github.com/caelen-cater/iris/internal/queue"
	"github.com/caelen-cater/iris/internal/remote/fakes3"
	"github.com/caelen-cater/iris/internal/update"
)

const program = "#!/bin/sh\necho iris version 2.1.0\n"

type env struct {
	t   *testing.T
	dir string
	url string
}

// Serve film 1 and leave out film 2
func newEnv(t *testing.T) env {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("IRIS_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	video := binary.BigEndian.AppendUint32([]byte("\x00\x00\x00\x10ftypisom\x00\x00\x00\x00\x00\x00\x00\x08moov"), 1008)
	video = append(append(video, "mdat"...), make([]byte, 1000)...)
	nomdex := fakenomdex.Handler(fakenomdex.Film(1, "Film 1", "1960-01-01"), fakenomdex.Film(2, "Film 2", "1960-01-01"))
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; p {
		case "/realdebrid=SECRETKEY/stream/movie/tt1.json":
			w.Write([]byte(`{"streams":[{"name":"720p","url":"` + s.URL + `/file"}]}`))
		case "/repos/caelen-cater/iris/releases/latest":
			fmt.Fprintf(w, `{"tag_name":"v2.1.0","assets":[{"name":"iris-%s-%s","size":%d,"browser_download_url":"%[4]s/new"},{"name":"checksums.txt","browser_download_url":"%[4]s/sums"}]}`, runtime.GOOS, runtime.GOARCH, len(program), s.URL)
		case "/sums":
			fmt.Fprintf(w, "%x  iris-%s-%s\n", sha256.Sum256([]byte(program)), runtime.GOOS, runtime.GOARCH)
		case "/new":
			w.Write([]byte(program))
		case "/file":
			w.Header().Set("Content-Type", "video/mp4")
			w.Write(video)
		default:
			if strings.HasPrefix(p, "/v1") {
				nomdex(w, r)
				return
			}
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	return env{t, t.TempDir(), s.URL}
}

func (e env) run(args ...string) (int, string, string) { return e.typed("", args...) }

// Stand in for the installed program
func (e env) exe() string { return filepath.Join(filepath.Dir(os.Getenv("IRIS_CONFIG")), "iris") }

func (e env) typed(in string, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	a := &app{in: strings.NewReader(in), out: &out, install: func() error { return nil }, updates: func(string) (update.Client, error) {
		return update.Client{Base: e.url, HTTP: http.DefaultClient, Exe: e.exe()}, nil
	}, newDoctor: func(c config.Config) (*doctor.Doctor, error) {
		d, err := doctor.New(c)
		if err == nil {
			d.Search = e.url + "/v1"
		}
		return d, err
	}, newRunner: func(c config.Config, on func(job.Event)) (*job.Runner, error) {
		r, err := job.New(c, on)
		if err == nil {
			if c.OnNomdex() {
				r.Nomdex.Base = e.url + "/v1"
			}
		}
		return r, err
	}}
	code := run(context.Background(), a, "2.0.0", args, &errOut)
	return code, out.String(), errOut.String()
}

func (e env) configure() {
	for k, v := range map[string]string{"search_key": fakenomdex.Key, "services": e.url + "/realdebrid=SECRETKEY/manifest.json", "download_dir": e.dir} {
		if code, _, err := e.run("config", "set", k, v); code != 0 {
			e.t.Fatalf("%s: %s", k, err)
		}
	}
}

func TestExitCodes(t *testing.T) {
	e := newEnv(t)
	if code, _, err := e.run("get", "movie", "1"); code != 2 || !strings.Contains(err, "search_key") {
		t.Errorf("no config: %d %s", code, err)
	}
	e.configure()
	for _, c := range []struct {
		want int
		args string
	}{
		{0, "get movie 1"}, {0, "get movie 1"}, {1, "get movie 2"}, {1, "get movie 9"},
		{2, "get movie x"}, {2, "get x"}, {2, "get 1"}, {2, "get tv"}, {2, "add 1"}, {2, "get fake0001 -s 1"}, {0, "get FAKE0001"}, {0, "get tt1"},
		{0, "get tmdb:movie:1"}, {1, "get tv fake0001"}, {1, "add tv fake0001"}, {1, "get fake0009"}, {2, "get book 1"}, {2, "get movie 1 -s 1"}, {2, "get tv 1 -e 1"},
		{2, "get movie 1 -q great"}, {2, "get movie"}, {2, "nonsense"}, {2, "get movie 1 --token x"},
		{2, "config set nope x"}, {2, "config set parallel 0"}, {1, "queue remove 7"}, {0, "search film"},
	} {
		if code, out, err := e.run(strings.Fields(c.args)...); code != c.want {
			t.Errorf("iris %s: %d, want %d\n%s%s", c.args, code, c.want, out, err)
		}
	}
}

func TestJSONLines(t *testing.T) {
	e := newEnv(t)
	e.configure()
	_, out, _ := e.run("get", "movie", "1", "--json")
	var events []string
	for l := range strings.Lines(out) {
		var v struct {
			Event, Path string
			Saved       int
		}
		if err := json.Unmarshal([]byte(l), &v); err != nil {
			t.Fatalf("%s: %v", l, err)
		}
		events = append(events, v.Event)
		if v.Event == "saved" {
			if _, err := os.Stat(v.Path); err != nil {
				t.Error(err)
			}
		}
	}
	if events[0] != "start" || events[len(events)-1] != "done" {
		t.Error(events)
	}
}

func TestQueueCommands(t *testing.T) {
	e := newEnv(t)
	e.configure()
	e.run("add", "movie", "1")
	e.run("add", "movie", "2")
	if code, _, err := e.run("add", "movie", "1"); code != 1 || !strings.Contains(err, "already in the queue") {
		t.Errorf("%d %s", code, err)
	}
	if code, out, _ := e.run("queue", "run"); code != 1 {
		t.Errorf("%d %s", code, out)
	}
	_, out, _ := e.run("queue")
	if strings.Contains(out, "Film 1") || !strings.Contains(out, "not available from your service") {
		t.Error(out)
	}
	e.run("queue", "remove", "2")
	if _, out, _ := e.run("queue"); out != "queue is empty\n" {
		t.Error(out)
	}
}

func TestOutputPathAndSecrets(t *testing.T) {
	e := newEnv(t)
	e.configure()
	want := filepath.Join(t.TempDir(), "sub", "exact.mkv")
	code, out, errOut := e.run("get", "movie", "1", "--output", want)
	if _, err := os.Stat(want); code != 0 || err != nil {
		t.Errorf("%d %v %s", code, err, errOut)
	}
	_, conf, _ := e.run("config")
	if strings.Contains(out+errOut+conf, "SECRETKEY") {
		t.Error("key was printed")
	}
}

func TestDryRun(t *testing.T) {
	e := newEnv(t)
	e.configure()
	e.run("config", "set", "download_dir", filepath.Join(e.dir, "new"))
	code, out, errOut := e.run("get", "movie", "1", "--dry-run")
	want := filepath.Join(e.dir, "new", "Movies", "Film 1 (1960) [fake0001]", "Film 1 (1960) [fake0001].mp4")
	if code != 0 || !strings.Contains(out, "size=1.0KiB") || !strings.Contains(out, want) || !strings.Contains(out, "planned=1") {
		t.Errorf("%d\n%s%s", code, out, errOut)
	}
	if es, _ := os.ReadDir(e.dir); len(es) != 0 {
		t.Errorf("dry run left %v", es)
	}
	_, out, _ = e.run("get", "movie", "1", "--dry-run", "--json")
	var v struct {
		Event, Path, Quality string
		Size                 int64
	}
	note, first, _ := strings.Cut(out, "\n")
	first, _, _ = strings.Cut(first, "\n")
	if !strings.Contains(note, `"reason":"skipped 2160p: it doesn't exist, 1080p: it doesn't exist"`) {
		t.Error(note)
	}
	if err := json.Unmarshal([]byte(first), &v); err != nil || v.Event != "plan" || v.Path != want || v.Size != 1032 || v.Quality != "720p" {
		t.Errorf("%+v %v", v, err)
	}
	if code, _, _ := e.run("get", "movie", "2", "--dry-run"); code != 1 {
		t.Errorf("missing film gave %d", code)
	}
}

func TestJSONErrors(t *testing.T) {
	e := newEnv(t)
	code, _, errOut := e.run("get", "movie", "1", "--json")
	var v struct {
		Event, Reason string
		Code          int
		Available     []string
	}
	if err := json.Unmarshal([]byte(errOut), &v); err != nil || code != 2 || v.Code != 2 || v.Reason == "" {
		t.Errorf("%d %s", code, errOut)
	}
	e.configure()
	code, out, _ := e.run("get", "movie", "1", "--json", "--quality", "4k")
	first, _, _ := strings.Cut(out, "\n")
	if err := json.Unmarshal([]byte(first), &v); err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(out, "\n") {
		if strings.Contains(l, `"failed","item"`) {
			json.Unmarshal([]byte(l), &v)
		}
	}
	if code != 1 || v.Reason != "can't get 2160p: it doesn't exist, available: 720p" || !slices.Equal(v.Available, []string{"720p"}) {
		t.Errorf("%d %+v\n%s", code, v, out)
	}
}

func TestSetup(t *testing.T) {
	e := newEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	// Get the key wrong twice and give a bad URL
	in := strings.Join([]string{"wrong", "ndx_wrong", "n", fakenomdex.Key, "nonsense", e.url, e.dir, "klingon", "en, ja", "", "y"}, "\n") + "\n"
	code, out, errOut := e.typed(in, "setup")
	c, err := config.Load()
	if code != 0 || err != nil || c.SearchKey != fakenomdex.Key || len(c.Services) != 1 || c.Services[0].URL != e.url || c.DownloadDir != e.dir || c.Audio != "en, ja" {
		t.Errorf("%d %+v %v\n%s%s", code, c, err, out, errOut)
	}
	if !strings.Contains(out, "Nomdex rejected") || !strings.Contains(out, "they start with ndx_") {
		t.Error(out)
	}
	// Enter keeps everything
	if code, out, _ := e.typed("\n\n\n\n\n\n", "setup"); code != 0 {
		t.Error(out)
	}
	if again, _ := config.Load(); !reflect.DeepEqual(again, c) {
		t.Errorf("changed to %+v", again)
	}
	if code, _, _ := e.typed("", "setup"); code != 2 {
		t.Errorf("no input gave %d", code)
	}
}

func TestDoctorProxy(t *testing.T) {
	e := newEnv(t)
	e.configure()
	p := fakeproxy.New(t)
	host := strings.TrimPrefix(e.url, "http://")
	p.Routes[host], p.Routes["1.1.1.1:443"] = host, host
	p.Names["one.one.one.one."] = "1.1.1.1"
	check := func(proxy string, want int, text string) {
		t.Helper()
		e.run("config", "set", "proxy", proxy)
		if code, out, _ := e.run("doctor"); code != want || !strings.Contains(out, text) || strings.Contains(out, "pw") {
			t.Errorf("%d\n%s", code, out)
		}
	}
	check(p.URL("socks5").String(), 0, "Works for everything")
	check(p.URL("http").String(), 0, "doesn't do UDP")
	p.NoUDP = true
	check(p.URL("socks5").String(), 0, "doesn't do UDP")
	check(strings.Replace(p.URL("socks5").String(), ":pw", ":no", 1), 1, "rejected its username or password")
	check("127.0.0.1:9", 1, "can't reach your proxy")
}

func TestDoctor(t *testing.T) {
	e := newEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	if code, out, _ := e.run("doctor"); code != 1 || !strings.Contains(out, "iris setup") {
		t.Errorf("no config: %d\n%s", code, out)
	}
	e.configure()
	code, out, _ := e.run("doctor")
	if code != 0 || !strings.Contains(out, "Nomdex works") || strings.Contains(out, "SECRETKEY") {
		t.Errorf("%d\n%s", code, out)
	}
	e.run("config", "set", "search_key", "ndx_bad")
	if code, out, _ := e.run("doctor"); code != 1 || !strings.Contains(out, "Nomdex rejected search_key") {
		t.Errorf("%d\n%s", code, out)
	}
	_, out, _ = e.run("doctor", "--json")
	for l := range strings.Lines(out) {
		var r doctor.Result
		if err := json.Unmarshal([]byte(l), &r); err != nil || r.Check == "" || r.State == "" {
			t.Errorf("%s %v", l, err)
		}
	}
}

func TestUpdate(t *testing.T) {
	e := newEnv(t)
	// Update even when the config can't be read
	os.WriteFile(os.Getenv("IRIS_CONFIG"), []byte("from_the_future = 1\n"), 0o600)
	os.WriteFile(e.exe(), []byte("old"), 0o755)
	if code, out, err := e.run("update", "--check"); code != 0 || out != "2.1.0 is out, you have 2.0.0, run: iris update\n" {
		t.Errorf("%d %s%s", code, out, err)
	}
	if b, _ := os.ReadFile(e.exe()); string(b) != "old" {
		t.Error("only checking changed the program")
	}
	_, out, _ := e.run("update", "--json")
	var v struct {
		Current, Latest string
		Updated         bool
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || !v.Updated || v.Current != "2.0.0" || v.Latest != "2.1.0" {
		t.Errorf("%s %v", out, err)
	}
	if b, _ := os.ReadFile(e.exe()); string(b) != program {
		t.Errorf("%q", b)
	}
}

func TestTip(t *testing.T) {
	e := newEnv(t)
	e.configure()
	a := &app{updates: func(string) (update.Client, error) { return update.Client{Base: e.url, HTTP: http.DefaultClient}, nil }}
	for version, want := range map[string]string{"2.0.0": "Iris 2.1.0 is out", "2.1.0": ""} {
		var b bytes.Buffer
		a.tip(context.Background(), version, &b)()
		if got := b.String(); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %q", version, got)
		}
	}
}

func TestPriority(t *testing.T) {
	e := newEnv(t)
	e.configure()
	_, out, _ := e.run("add", "movie", "1", "--priority", "3", "--json")
	var it queue.Item
	if err := json.Unmarshal([]byte(out), &it); err != nil || it.Priority == nil || *it.Priority != 3 {
		t.Errorf("%s %v", out, err)
	}
	for _, args := range [][]string{{"--priority", "2", "--no-priority"}, {"--priority", "-1"}} {
		if code, _, _ := e.run(append([]string{"get", "movie", "1"}, args...)...); code != 2 {
			t.Errorf("%v gave %d", args, code)
		}
	}
}

func TestProfiles(t *testing.T) {
	e := newEnv(t)
	e.configure()
	other := filepath.Join(e.dir, "laptop")
	for _, args := range [][]string{{"quality", "720p"}, {"download_dir", other}} {
		if code, _, err := e.run("config", "set", args[0], args[1], "--profile", "laptop"); code != 0 {
			t.Fatal(err)
		}
	}
	if _, out, _ := e.run("profiles"); !strings.Contains(out, "laptop") || !strings.Contains(out, "quality=720p") {
		t.Error(out)
	}
	if _, out, _ := e.run("get", "movie", "1", "--dry-run", "--profile", "laptop"); !strings.Contains(out, other) {
		t.Error(out)
	}
	if code, _, err := e.run("get", "movie", "1", "-p", "nope"); code != 2 || !strings.Contains(err, "you have laptop") {
		t.Errorf("%d %s", code, err)
	}
	_, out, _ := e.run("add", "movie", "1", "-p", "laptop", "--json")
	var it queue.Item
	if err := json.Unmarshal([]byte(out), &it); err != nil || it.Profile != "laptop" {
		t.Errorf("%s %v", out, err)
	}
	// Normal settings shouldn't pick up the profile
	if c, _ := config.Load(); c.Quality != "best" || c.DownloadDir != e.dir {
		t.Error("profile leaked into the normal settings")
	}
	if code, _, _ := e.run("profiles", "remove", "laptop"); code != 0 {
		t.Error("not removed")
	}
	if c, _ := config.Load(); len(c.Profiles) != 0 {
		t.Error("still there")
	}
}

func TestHooks(t *testing.T) {
	e := newEnv(t)
	e.configure()
	if _, out, _ := e.run("hooks", "list"); !strings.Contains(out, "no hooks yet") {
		t.Error(out)
	}
	log := filepath.Join(t.TempDir(), "log")
	c, _ := config.Load()
	c.Hooks = map[string][]string{"finished": {"cat >> " + log, "exit 4"}, "added": {"cat >> " + log}}
	c.Save()
	if _, out, _ := e.run("hooks", "list"); strings.Count(out, "finished") != 2 || !strings.Contains(out, "exit 4") {
		t.Error(out)
	}
	if code, out, _ := e.run("hooks", "test", "added"); code != 0 || !strings.Contains(out, "ok cat") {
		t.Errorf("%d %s", code, out)
	}
	if code, out, _ := e.run("hooks", "test", "finished"); code != 1 || !strings.Contains(out, "failed exit 4") {
		t.Errorf("%d %s", code, out)
	}
	for _, x := range []string{"failed", "nonsense"} {
		if code, _, _ := e.run("hooks", "test", x); code != 2 {
			t.Errorf("%s gave %d", x, code)
		}
	}
	os.Remove(log)
	e.run("add", "movie", "1", "--no-hooks")
	if _, err := os.Stat(log); err == nil {
		t.Error("--no-hooks ran one")
	}
	e.run("queue", "remove", "1")
	e.run("add", "movie", "1")
	code, _, errOut := e.run("get", "movie", "1", "--json")
	b, _ := os.ReadFile(log)
	if code != 0 || strings.Count(string(b), "\n") != 2 || !strings.Contains(string(b), `"title":"Film 1","year":"1960"`) || strings.Contains(string(b), "SECRETKEY") {
		t.Errorf("%d %s", code, b)
	}
	if strings.Count(errOut, "\n") != 1 || !strings.Contains(errOut, `"event":"warning"`) {
		t.Error(errOut)
	}
}

func TestServices(t *testing.T) {
	e := newEnv(t)
	e.configure()
	if code, out, _ := e.run("services", "add", "stremio://127.0.0.1:1/key=OTHERSECRET/manifest.json", "--first"); code != 1 || !strings.Contains(out, "fail") || strings.Contains(out, "OTHERSECRET") {
		t.Errorf("%d %s", code, out)
	}
	if c, _ := config.Load(); len(c.Services) != 2 || c.Services[0].URL != "stremio://127.0.0.1:1/key=OTHERSECRET/manifest.json" {
		t.Errorf("%q", c.Services)
	}
	// One being down doesn't stop the other
	code, out, errOut := e.run("get", "movie", "1")
	if code != 0 || !strings.Contains(out, "can't be reached") || strings.Contains(out+errOut, "SECRET") {
		t.Errorf("%d %s%s", code, out, errOut)
	}
	if _, out, _ := e.run("services"); strings.Contains(out, "SECRET") || strings.Count(out, "127.0.0.1") != 2 {
		t.Error(out)
	}
	for _, args := range [][]string{{"add", "not a url"}, {"add", "ftp://x/y"}, {"add", e.url + "/realdebrid=SECRETKEY/manifest.json"}, {"remove", "3"}, {"for", "1", "music"}, {"for", "9", "tv"}, {"add", "https://x.example", "--for", "games"}} {
		if code, _, _ := e.run(append([]string{"services"}, args...)...); code != 2 {
			t.Errorf("%v gave %d", args, code)
		}
	}
	if code, _, _ := e.run("services", "for", "1", "tv,", "Movies"); code != 0 {
		t.Error("not changed")
	}
	if _, out, _ := e.run("services", "--json"); !strings.Contains(out, `"for":["movies","tv"]`) {
		t.Error(out)
	}
	if code, _, _ := e.run("services", "remove", "1"); code != 0 {
		t.Error("not removed")
	}
	e.run("services", "for", "1", "tv")
	os.RemoveAll(filepath.Join(e.dir, "Movies"))
	if _, out, _ := e.run("services"); !strings.Contains(out, "TV shows") {
		t.Error(out)
	}
	if code, out, _ := e.run("get", "movie", "1"); code != 1 || !strings.Contains(out, "none of them are for movies") {
		t.Errorf("%d %s", code, out)
	}
	if _, out, _ := e.run("doctor"); !strings.Contains(out, "None of your services are for movies") {
		t.Error(out)
	}
	if code, _, _ := e.run("services", "add", "https://127.0.0.1:1/films", "--for", "movies"); code != 1 {
		t.Error("not added")
	}
	if c, _ := config.Load(); len(c.Services) != 2 || c.Services[1].For != "movies" {
		t.Errorf("%q", c.Services)
	}
	e.run("services", "remove", "2")
	e.run("services", "for", "1", "everything")
	if code, _, err := e.run("config", "set", "rd_key", "x"); code != 2 || !strings.Contains(err, "in its URL") {
		t.Errorf("%d %s", code, err)
	}
	if code, _, err := e.run("get", "movie", "1"); code != 0 {
		t.Error(err)
	}
}

func TestPause(t *testing.T) {
	e := newEnv(t)
	e.configure()
	e.run("add", "movie", "1")
	check := func(want string, code int, args ...string) {
		t.Helper()
		c, out, errOut := e.run(append([]string{"queue"}, args...)...)
		if c != code || !strings.Contains(out+errOut, want) {
			t.Errorf("%v gave %d\n%s%s", args, c, out, errOut)
		}
	}
	check(`paused id=1 title="Film 1 (1960)"`, 0, "pause", "1")
	check("already paused id=1", 0, "pause", "1")
	check(`"state":"paused"`, 0, "--json")
	check("paused the queue", 0, "pause")
	check("the queue is already paused", 0, "pause")
	check("the queue is paused, carry on with", 0)
	check("the queue is paused, carry on with", 0, "run")
	check("still paused by itself id=1", 0, "resume")
	check("the queue isn't paused", 0, "resume")
	check(`"state":"waiting"`, 0, "resume", "1", "--json")
	check("not paused id=1", 0, "resume", "1")
	check(`{"changed":true,"paused":true}`, 0, "pause", "--json")
	check("not in the queue", 1, "pause", "9")
	check("isn't a queue ID", 2, "pause", "x")
	e.run("queue", "resume")
	check("saved=1", 0, "run")
}

func TestCheckOneTitle(t *testing.T) {
	e := newEnv(t)
	e.configure()
	bad := map[string]string{}
	for _, n := range []string{"1", "2"} {
		bad[n] = filepath.Join(e.dir, "Film "+n+" (1960) ["+n+"].mp4")
		os.WriteFile(bad[n], []byte("not a video"), 0o644)
	}
	if code, out, _ := e.run("check", "film", "2"); code != 1 || strings.Contains(out, "Film 1") || !strings.Contains(out, "Film 2") {
		t.Errorf("%d %s", code, out)
	}
	if code, _, err := e.run("check", "film"); code != 1 || !strings.Contains(err, "did you mean: Film 1 (1960), Film 2 (1960)") {
		t.Errorf("%d %s", code, err)
	}
	// Film 2 can't be found, so only film 1 is replaced
	if code, out, err := e.run("check", "--fix", "film 1"); code != 0 {
		t.Errorf("%d %s%s", code, out, err)
	}
	if code, _, _ := e.run("check", "--fix", "film 2"); code != 1 {
		t.Errorf("film 2 gave %d", code)
	}
	one, _ := os.Stat(bad["1"])
	if two, err := os.ReadFile(bad["2"]); one.Size() < 1000 || err != nil || string(two) != "not a video" {
		t.Error("wrong files changed")
	}
}

func TestHelp(t *testing.T) {
	e := newEnv(t)
	for _, args := range [][]string{{"--help"}, {"help"}, {}} {
		code, out, _ := e.run(args...)
		for _, want := range []string{"Iris - Media Downloader CLI", "https://caelen.dev", "https://github.com/caelen-cater/iris", "Apache License", "--debug"} {
			if code != 0 || !strings.Contains(out, want) {
				t.Errorf("%v gave %d without %s", args, code, want)
			}
		}
	}
}

func TestDebug(t *testing.T) {
	e := newEnv(t)
	e.configure()
	if _, _, errOut := e.run("get", "movie", "1"); strings.Contains(errOut, "debug") {
		t.Errorf("showed details without asking: %s", errOut)
	}
	os.RemoveAll(e.dir)
	code, _, errOut := e.run("get", "movie", "1", "--debug")
	if code != 0 || strings.Count(errOut, "debug: GET 127.0.0.1") < 3 {
		t.Errorf("gave %d: %s", code, errOut)
	}
	_, _, lines := e.run("get", "movie", "2", "--debug", "--json")
	for l := range strings.Lines(lines) {
		if !json.Valid([]byte(l)) {
			t.Errorf("not JSON: %s", l)
		}
	}
	for _, key := range []string{"SECRETKEY", "api_key", "tt1"} {
		if strings.Contains(errOut+lines, key) {
			t.Errorf("showed %s", key)
		}
	}
	if !strings.Contains(lines, `"event":"debug"`) {
		t.Errorf("no details in JSON: %s", lines)
	}
}

func TestMirrors(t *testing.T) {
	e := newEnv(t)
	e.configure()
	s, m := fakes3.New(t)
	if _, out, _ := e.run("mirrors"); !strings.Contains(out, "files stay on this computer") {
		t.Error(out)
	}
	// Get the type and the address wrong once
	in := strings.Join([]string{"ftp", "s3", "films", m.Endpoint + "/films", m.Endpoint, m.AccessKey, m.SecretKey, "media"}, "\n") + "\n"
	code, out, errOut := e.typed(in, "mirrors", "add", "b2")
	if code != 0 || !strings.Contains(out, "b2 works") || strings.Contains(out+errOut, "FAKE") {
		t.Errorf("%d\n%s%s", code, out, errOut)
	}
	if _, out, _ := e.run("mirrors"); !strings.Contains(out, "s3://films/media") {
		t.Error(out)
	}
	if _, out, _ := e.run("config"); !strings.Contains(out, "mirrors.b2.secret_key") || strings.Contains(out, "FAKESECRET") {
		t.Error(out)
	}
	if code, out, _ := e.run("doctor"); code != 0 || !strings.Contains(out, "b2 works") {
		t.Errorf("%d\n%s", code, out)
	}
	for _, bad := range []string{"b2", "a b"} {
		if code, _, _ := e.typed(in, "mirrors", "add", bad); code != 2 {
			t.Errorf("%q gave %d", bad, code)
		}
	}
	if code, _, errOut := e.typed("s3\nfilms\n", "mirrors", "add", "x"); code != 2 || !strings.Contains(errOut, "nothing was added") {
		t.Errorf("stopped early gave %d %s", code, errOut)
	}
	// It has to work before it's added
	wrong := strings.Join([]string{"s3", "nope", m.Endpoint, m.AccessKey, m.SecretKey, "", "n"}, "\n") + "\n"
	if code, out, _ := e.typed(wrong, "mirrors", "add", "x"); code != 1 || !strings.Contains(out, "no bucket called nope") {
		t.Errorf("%d\n%s", code, out)
	}

	code, out, errOut = e.run("get", "movie", "1", "--json")
	if code != 0 || len(s.Files) != 1 || !strings.Contains(out, `"mirror":"b2"`) || !strings.Contains(out, `"path":"s3://films/media/`) {
		t.Errorf("%d, %d files\n%s%s", code, len(s.Files), out, errOut)
	}
	if code, _, _ := e.run("mirrors", "remove", "b2"); code != 0 {
		t.Error(code)
	}
	if code, _, _ := e.run("mirrors", "remove", "b2"); code != 2 {
		t.Error("removed it twice")
	}
	if c, _ := config.Load(); len(c.Mirrors) != 0 {
		t.Errorf("%+v", c.Mirrors)
	}
}

func TestSearchServer(t *testing.T) {
	e := newEnv(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	e.run("config", "set", "search_key", fakenomdex.Key)
	if _, out, _ := e.run("config", "set", "search_url", e.url+"/v1"); !strings.Contains(out, "Removed search_key") {
		t.Error(out)
	}
	if code, out, _ := e.run("doctor"); code != 1 || !strings.Contains(out, "127.0.0.1 needs a key") {
		t.Errorf("%d\n%s", code, out)
	}
	e.run("config", "set", "search_key", fakenomdex.Key)
	in := strings.Join([]string{e.url, e.dir, "", "", "n"}, "\n") + "\n"
	if code, out, errOut := e.typed(in, "setup"); code != 0 || !strings.Contains(out, "127.0.0.1 works") || strings.Contains(out, "Nomdex key") {
		t.Errorf("%d\n%s%s", code, out, errOut)
	}
	if code, out, _ := e.run("search", "film"); code != 0 || !strings.Contains(out, "Film 1") {
		t.Errorf("%d\n%s", code, out)
	}
	if code, out, _ := e.run("doctor"); code != 0 || !strings.Contains(out, "search       127.0.0.1 works") {
		t.Errorf("%d\n%s", code, out)
	}
}
