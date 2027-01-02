package doctor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/format"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/nomdex"
	"github.com/caelen-cater/iris/internal/notice"
	"github.com/caelen-cater/iris/internal/queue"
	"github.com/caelen-cater/iris/internal/remote"
	"github.com/caelen-cater/iris/internal/service"
	"github.com/caelen-cater/iris/internal/source"
	"github.com/caelen-cater/iris/internal/worker"
)

type State string

const (
	OK   State = "ok"
	Warn State = "warn"
	Fail State = "fail"
)

type Result struct {
	Check  string `json:"check"`
	State  State  `json:"state"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

type Doctor struct {
	Cfg config.Config
	// Where searches go
	Search string
	HTTP   *http.Client
}

func New(c config.Config) (*Doctor, error) {
	h, err := netx.Client(c.Proxy)
	if err != nil {
		return nil, err
	}
	h.Timeout = 20 * time.Second
	return &Doctor{Cfg: c, Search: nomdex.New(c, h).Base, HTTP: h}, nil
}

// Run every check that applies
func (d *Doctor) Run(ctx context.Context, emit func(Result)) (failed int) {
	checks := []func(context.Context) Result{d.File}
	if d.Cfg.Proxy != "" {
		checks = append(checks, d.Proxy)
	}
	checks = append(checks, d.Token)
	if len(d.Cfg.Services) == 0 {
		checks = append(checks, d.Service)
	}
	for _, s := range d.Cfg.Services {
		checks = append(checks, func(ctx context.Context) Result { return d.service(ctx, s) })
	}
	for _, t := range config.Types {
		if len(d.Cfg.Services) > 0 && !slices.ContainsFunc(d.Cfg.Services, func(s config.Service) bool { return s.Has(t.Key) }) {
			r := Result{Check: "service"}.warn("None of your services are for "+t.Name, "iris services add --for "+t.Key)
			checks = append(checks, func(context.Context) Result { return r })
		}
	}
	checks = append(checks, d.Folder, d.Unfinished)
	for _, m := range d.Cfg.Mirrors {
		checks = append(checks, func(ctx context.Context) Result { return d.Mirror(ctx, m) })
	}
	checks = append(checks, d.Worker, d.Queue, d.Notices)
	for _, c := range checks {
		if ctx.Err() != nil {
			return failed
		}
		r := c(ctx)
		if r.State == Fail {
			failed++
		}
		emit(r)
	}
	return failed
}

func (d *Doctor) File(context.Context) Result {
	r := Result{Check: "config", State: OK}
	p, err := config.Path()
	if err != nil {
		return r.fail(err.Error(), "")
	}
	st, err := os.Stat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return r.fail("No config file yet", "iris setup")
	case err != nil:
		return r.fail(err.Error(), "")
	case runtime.GOOS != "windows" && st.Mode().Perm()&0o077 != 0:
		return r.warn("Other users on this computer can read your keys", "chmod 600 "+p)
	}
	r.Detail = p
	return r
}

func (d *Doctor) Proxy(ctx context.Context) Result {
	r := Result{Check: "proxy", State: OK, Detail: "Works for everything, torrents too"}
	const fix = "iris config set proxy"
	u, err := config.ParseProxy(d.Cfg.Proxy)
	if err != nil {
		return r.fail(err.Error(), fix)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	t := netx.Tunnel{URL: u}
	c, err := t.Dial(ctx, "1.1.1.1:443")
	if err != nil {
		return r.fail(err.Error(), fix)
	}
	c.Close()
	if err := t.UDP(ctx); err != nil {
		return r.warn("It doesn't do UDP, so torrents find fewer people", "Use a socks5 proxy that does UDP")
	}
	return r
}

func (d *Doctor) Token(ctx context.Context) Result {
	c := nomdex.New(d.Cfg, d.HTTP)
	c.Base = d.Search
	r := Result{Check: "search", State: OK, Detail: c.Name() + " works"}
	const server, key = "iris config set search_url", "iris config set search_key"
	if c.Key == "" && c.Other == "" {
		return r.fail("No key set, get one from nomdex.org/keys", key)
	}
	s, err := c.Server(ctx)
	if err == nil && c.Key == "" && s.Key == "required" {
		return r.fail(c.Name()+" needs a key", key)
	}
	fix := server
	if err == nil {
		fix, err = key, c.Ping(ctx)
	}
	switch {
	case netx.Offline(err):
		return r.fail(err.Error(), d.connection())
	case err != nil:
		return r.fail(err.Error(), fix)
	case !slices.Contains(s.Levels, "search"):
		return r.fail(c.Name()+" can't search, only look up IDs", server)
	case !slices.Contains(s.Types, string(nomdex.Movie)) && !slices.Contains(s.Types, string(nomdex.TV)):
		return r.warn(c.Name()+" has no films or shows", server)
	}
	return r
}

// Service checks them all and gives the first problem
func (d *Doctor) Service(ctx context.Context) Result {
	r := Result{Check: "service", State: OK}
	if len(d.Cfg.Services) == 0 {
		return r.fail("No service set", "iris services add")
	}
	for _, s := range d.Cfg.Services {
		if r = d.service(ctx, s); r.State != OK {
			return r
		}
	}
	return r
}

func (d *Doctor) service(ctx context.Context, service config.Service) Result {
	name := service.Name()
	r := Result{Check: "service", State: OK, Detail: name + " is answering"}
	if service.For != "" {
		r.Detail += ", used for " + service.What()
	}
	req, err := http.NewRequestWithContext(ctx, "GET", source.Resource(service.URL, "manifest.json"), nil)
	if err != nil {
		return r.fail(name+" isn't a valid URL", "iris services")
	}
	req.Header.Set("User-Agent", netx.UserAgent())
	res, err := d.HTTP.Do(req)
	if err != nil {
		return r.fail(name+": "+netx.Scrub(err).Error(), "Check the address with: iris services")
	}
	defer res.Body.Close()
	var no netx.Refused
	if errors.As(netx.Refuse(res), &no) && (no.Blocked() || no.Code >= 500) {
		return r.fail(no.Error(), "")
	}
	var m struct {
		Name      string `json:"name"`
		Resources []any  `json:"resources"`
	}
	if res.StatusCode != http.StatusOK || json.NewDecoder(res.Body).Decode(&m) != nil || m.Name == "" {
		return r.warn(name+" answered, but not like a Stremio add-on", "Copy its URL again, it usually ends in /manifest.json")
	}
	for _, x := range m.Resources {
		if o, ok := x.(map[string]any); ok {
			x = o["name"]
		}
		if x == "stream" {
			return r
		}
	}
	return r.warn(name+" doesn't offer any streams", "Use a different add-on")
}

func (d *Doctor) Folder(context.Context) Result {
	r := Result{Check: "folder", State: OK, Detail: d.Cfg.DownloadDir}
	const fix = "iris config set download_dir"
	dir, err := writable(d.Cfg.DownloadDir)
	if err != nil {
		return r.fail(err.Error(), fix)
	}
	if n, ok := free(dir); ok {
		r.Detail += ", " + format.Size(n) + " free"
		if n < 10<<30 {
			return r.warn(r.Detail, "Free up some space or change download_dir")
		}
	}
	return r
}

// Find the closest folder that exists and test it, the rest gets made on the first download
func writable(dir string) (string, error) {
	st, err := os.Stat(dir)
	for errors.Is(err, fs.ErrNotExist) && dir != filepath.Dir(dir) {
		dir = filepath.Dir(dir)
		st, err = os.Stat(dir)
	}
	if err != nil {
		return dir, err
	}
	if !st.IsDir() {
		return dir, fmt.Errorf("%s is a file", dir)
	}
	f, err := os.CreateTemp(dir, ".iris-*")
	if err != nil {
		return dir, fmt.Errorf("Can't write to %s", dir)
	}
	f.Close()
	return dir, os.Remove(f.Name())
}

func (d *Doctor) Unfinished(context.Context) Result {
	r := Result{Check: "unfinished", State: OK}
	const fix = "iris config set downloading_dir"
	p, err := d.Cfg.Unfinished()
	if err != nil {
		return r.fail(err.Error(), fix)
	}
	near, err := writable(p)
	if err != nil {
		return r.fail(err.Error(), fix)
	}
	if lib, err := writable(d.Cfg.DownloadDir); err == nil && !sameDrive(near, lib) {
		return r.warn(p+" is on a different drive to your library, so finished files are copied instead of moved", fix)
	}
	r.Detail = p
	return r
}

func (d *Doctor) Mirror(ctx context.Context, m config.Mirror) Result {
	r := Result{Check: "mirror", State: OK, Detail: m.Name + " works"}
	const fix = "Check its settings with: iris config"
	p, err := remote.Quick(m, d.Cfg.Proxy)
	var u remote.UnknownHost
	if errors.As(err, &u) {
		return r.fail(m.Name+" isn't trusted yet", "If this is its key: iris config set mirrors."+m.Name+".host_key "+u.Fingerprint)
	}
	if err != nil {
		return r.fail(m.Name+": "+err.Error(), fix)
	}
	defer p.Close()
	ctx, stop := context.WithTimeout(ctx, 30*time.Second)
	defer stop()
	if err := p.Test(ctx); err != nil {
		return r.fail(m.Name+": "+err.Error(), fix)
	}
	return r
}

func (d *Doctor) Worker(context.Context) Result {
	r := Result{Check: "worker", State: OK, Detail: "Running"}
	s, up := worker.Current()
	switch {
	case up && s.Problem != "":
		return r.fail(s.Problem, "")
	case up:
		return r
	case service.Installed():
		return r.fail("Installed but not running", "iris worker install")
	}
	return r.warn("Not installed, the queue only runs while Iris is open", "iris worker install")
}

func (d *Doctor) Queue(context.Context) Result {
	r := Result{Check: "queue", State: OK}
	q, err := queue.Open()
	if err != nil {
		return r.fail(err.Error(), "")
	}
	items, err := q.Items()
	if err != nil {
		return r.fail(err.Error(), "")
	}
	bad := 0
	for _, it := range items {
		if it.State == queue.Failed {
			bad++
		}
	}
	r.Detail = fmt.Sprintf("%d in the queue", len(items))
	if bad > 0 {
		return r.warn(fmt.Sprintf("%d in the queue, %d failed", len(items), bad), "iris queue")
	}
	return r
}

func (d *Doctor) Notices(context.Context) Result {
	r := Result{Check: "notices", State: OK, Detail: "No unknown message clips"}
	ns, err := notice.List()
	if err != nil {
		return r.fail(err.Error(), "")
	}
	n := 0
	for _, x := range ns {
		if x.Kind == notice.Unknown {
			n++
		}
	}
	if n > 0 {
		return r.warn(fmt.Sprintf("%d message clips Iris doesn't recognise", n), "iris notices")
	}
	return r
}

func (d *Doctor) connection() string {
	if d.Cfg.Proxy != "" {
		return "Check your connection and proxy"
	}
	return "Check your connection"
}

func (r Result) fail(detail, fix string) Result {
	r.State, r.Detail, r.Fix = Fail, detail, fix
	return r
}

func (r Result) warn(detail, fix string) Result {
	r.State, r.Detail, r.Fix = Warn, detail, fix
	return r
}
