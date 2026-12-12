package cli

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/job"
)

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
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; p {
		case "/3/movie/1", "/3/movie/2":
			id := p[len(p)-1:]
			w.Write([]byte(`{"title":"Film ` + id + `","release_date":"1960-01-01","external_ids":{"imdb_id":"tt` + id + `"}}`))
		case "/3/search/multi":
			w.Write([]byte(`{"results":[{"id":1,"media_type":"movie","title":"Film 1","release_date":"1960-01-01"},{"id":5,"media_type":"person"}]}`))
		case "/realdebrid=SECRETKEY/stream/movie/tt1.json":
			w.Write([]byte(`{"streams":[{"name":"720p","url":"` + s.URL + `/file"}]}`))
		case "/file":
			w.Header().Set("Content-Type", "video/mp4")
			w.Write(video)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(s.Close)
	return env{t, t.TempDir(), s.URL}
}

func (e env) run(args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	a := &app{out: &out, install: func() error { return nil }, newRunner: func(c config.Config, on func(job.Event)) (*job.Runner, error) {
		r, err := job.New(c, on)
		if err == nil {
			r.TMDB.Base = e.url + "/3"
		}
		return r, err
	}}
	code := run(context.Background(), a, "2.0.0", args, &errOut)
	return code, out.String(), errOut.String()
}

func (e env) configure() {
	for k, v := range map[string]string{"tmdb_token": "tok", "rd_key": "SECRETKEY", "service_url": e.url + "/", "download_dir": e.dir} {
		if code, _, err := e.run("config", "set", k, v); code != 0 {
			e.t.Fatalf("%s: %s", k, err)
		}
	}
}

func TestExitCodes(t *testing.T) {
	e := newEnv(t)
	if code, _, err := e.run("get", "movie", "1"); code != 2 || !strings.Contains(err, "tmdb_token") {
		t.Errorf("no config: %d %s", code, err)
	}
	e.configure()
	for _, c := range []struct {
		want int
		args string
	}{
		{0, "get movie 1"}, {0, "get movie 1"}, {1, "get movie 2"}, {1, "get movie 9"},
		{2, "get movie x"}, {2, "get book 1"}, {2, "get movie 1 -s 1"}, {2, "get tv 1 -e 1"},
		{2, "get movie 1 -q great"}, {2, "get movie"}, {2, "nonsense"}, {2, "get movie 1 --rd-key x"},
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

func TestJSONErrors(t *testing.T) {
	e := newEnv(t)
	code, _, errOut := e.run("get", "movie", "1", "--json")
	var v struct {
		Event, Reason string
		Code          int
	}
	if err := json.Unmarshal([]byte(errOut), &v); err != nil || code != 2 || v.Code != 2 || v.Reason == "" {
		t.Errorf("%d %s", code, errOut)
	}
}

func TestHelp(t *testing.T) {
	e := newEnv(t)
	for _, args := range [][]string{{"--help"}, {"help"}, {}} {
		code, out, _ := e.run(args...)
		for _, want := range []string{"IRIS", "https://caelen.dev", "https://github.com/caelen-cater/iris", "Apache License", "--debug"} {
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
