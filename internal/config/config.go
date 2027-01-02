package config

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

type Config struct {
	DownloadDir    string                    `toml:"download_dir"`
	DownloadingDir string                    `toml:"downloading_dir"`
	Quality        string                    `toml:"quality"`
	HDR            string                    `toml:"hdr"`
	Codecs         string                    `toml:"codecs"`
	Parallel       int                       `toml:"parallel"`
	Priority       int                       `toml:"priority"`
	Audio          string                    `toml:"audio_languages"`
	Subtitles      string                    `toml:"subtitle_languages"`
	SpeedLimit     string                    `toml:"speed_limit"`
	SpeedHours     string                    `toml:"speed_limit_hours"`
	Services       []Service                 `toml:"services"`
	SearchURL      string                    `toml:"search_url"`
	SearchKey      string                    `toml:"search_key"`
	Proxy          string                    `toml:"proxy"`
	HookTimeout    int                       `toml:"hook_timeout"`
	Mirrors        []Mirror                  `toml:"mirrors,omitempty"`
	Profiles       map[string]map[string]any `toml:"profiles,omitempty"`
	Hooks          map[string][]string       `toml:"hooks,omitempty"`
	// Only read, to turn it into a mirror or to drop them
	Old      *Mirror `toml:"sftp,omitempty"`
	OldToken string  `toml:"tmdb_token,omitempty"`
	OldRD    string  `toml:"rd_key,omitempty"`
}

var HookEvents = []string{"added", "started", "ready", "finished", "failed", "paused", "resumed", "queue-finished"}

const Nomdex = "https://api.nomdex.org/v1"

func Default() Config {
	home, _ := os.UserHomeDir()
	return Config{
		DownloadDir: filepath.Join(home, "Media"),
		SearchURL:   Nomdex,
		Quality:     "best",
		Parallel:    3,
		Priority:    1,
		HookTimeout: 30,
	}
}

func Path() (string, error) {
	if p := os.Getenv("IRIS_CONFIG"); p != "" {
		return p, nil
	}
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "iris", "config.toml"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", "iris", "config.toml"), nil
}

func Load() (Config, error) {
	c := Default()
	p, err := Path()
	if err != nil {
		return c, err
	}
	md, err := toml.DecodeFile(p, &c)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, fmt.Errorf("%s: %w", p, err)
	}
	// Catch typos in setting names
	if u := md.Undecoded(); len(u) > 0 {
		return c, fmt.Errorf("%s: unknown setting %q", p, u[0].String())
	}
	c.moveSFTP()
	if host := searchHost(c.SearchURL); host == "api.themoviedb.org" || host == "api.tmdb.org" {
		c.SearchURL = Nomdex
	}
	// Drop keys that were for TMDB
	if c.OnNomdex() && checkKey(c.SearchKey) != nil {
		c.SearchKey = ""
	}
	c.OldToken, c.OldRD = "", ""
	for i, m := range c.Mirrors {
		if m.Type == SFTP && m.Port == 0 {
			c.Mirrors[i].Port = 22
		}
	}
	if err := c.checkMirrors(); err != nil {
		return c, fmt.Errorf("%s: %w", p, err)
	}
	for i, s := range c.Services {
		if c.Services[i].For, err = ParseTypes(s.For); err != nil {
			return c, fmt.Errorf("%s: %s: %w", p, s.Name(), err)
		}
	}
	for _, f := range c.Fields() {
		if err := f.Set(&c, f.Get(c)); err != nil {
			return c, fmt.Errorf("%s: %s: %w", p, f.Key, err)
		}
	}
	for e := range c.Hooks {
		if !slices.Contains(HookEvents, e) {
			return c, fmt.Errorf("%s: there's no hook event called %q, use %s", p, e, strings.Join(HookEvents, ", "))
		}
	}
	for _, n := range c.ProfileNames() {
		if _, err := c.With(n); err != nil {
			return c, fmt.Errorf("%s: %w", p, err)
		}
	}
	return c, nil
}

func (c *Config) tidy() {
	c.DownloadDir = expand(c.DownloadDir)
	c.DownloadingDir = expand(c.DownloadingDir)
}

func (c Config) Save() error {
	p, err := Path()
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Write with 0600 permissions
	f, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := toml.NewEncoder(f).Encode(c); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}

// Find where unfinished files go, next to the library unless set
func (c Config) Unfinished() (string, error) {
	lib, err := filepath.Abs(c.DownloadDir)
	if err != nil {
		return "", err
	}
	d := c.DownloadingDir
	if d == "" {
		d = filepath.Join(filepath.Dir(lib), "Downloading")
	}
	if d, err = filepath.Abs(d); err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(lib, d); err == nil && filepath.IsLocal(rel) {
		return "", fmt.Errorf("unfinished files can't go inside the library, change downloading_dir to a folder outside %s", lib)
	}
	return d, nil
}

// List settings needed to download
func (c Config) Missing() []string {
	var m []string
	// Other servers might not need one
	if c.SearchKey == "" && c.OnNomdex() {
		m = append(m, "search_key")
	}
	if len(c.Services) == 0 {
		m = append(m, "services")
	}
	return m
}

// OnNomdex is if searches go to Nomdex and not another server
func (c Config) OnNomdex() bool { return searchHost(c.SearchURL) == searchHost(Nomdex) }

func searchHost(s string) string {
	u, err := url.Parse(cmp.Or(s, Nomdex))
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// Name a service without its path, which can have keys in it
func ServiceName(s string) string {
	if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "service"
}

// Bare host:port means socks5
func ParseProxy(s string) (*url.URL, error) {
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return nil, errors.New("proxy is not a valid URL")
		}
		switch u.Scheme {
		case "socks5", "socks5h", "http", "https":
		default:
			return nil, fmt.Errorf("proxy type %q is not supported", u.Scheme)
		}
		if u.Host == "" {
			return nil, errors.New("proxy has no host")
		}
		return u, nil
	}
	p := strings.SplitN(s, ":", 4)
	if (len(p) != 2 && len(p) != 4) || p[0] == "" || p[1] == "" {
		return nil, errors.New("proxy should be host:port or host:port:user:pass")
	}
	u := &url.URL{Scheme: "socks5", Host: p[0] + ":" + p[1]}
	if len(p) == 4 {
		u.User = url.UserPassword(p[2], p[3])
	}
	return u, nil
}

func expand(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

func StateDir() (string, error) {
	d := os.Getenv("XDG_STATE_HOME")
	if d == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		d = filepath.Join(home, ".local", "state")
	}
	d = filepath.Join(d, "iris")
	return d, os.MkdirAll(d, 0o700)
}
