package config

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/caelen-cater/iris/internal/lang"
	"github.com/caelen-cater/iris/internal/throttle"
	"github.com/caelen-cater/iris/internal/video"
)

// One setting for the config command and settings screen
type Field struct {
	Key    string
	Help   string
	Secret bool
	// Can be different in a profile
	Profile bool
	ptr     func(*Config) any
	check   func(string) error
}

var Fields = []Field{
	{Key: "tmdb_token", Help: "TMDB read token or API key", Secret: true, ptr: func(c *Config) any { return &c.TMDBToken }},
	{Key: "services", Help: "Stremio add-on URLs to look for media on, tried in order", ptr: func(c *Config) any { return &c.Services }, check: checkServices},
	{Key: "rd_key", Help: "Optional Real-Debrid API key, only used to check your subscription", Secret: true, ptr: func(c *Config) any { return &c.RDKey }},
	{Key: "download_dir", Help: "Where files are saved", Profile: true, ptr: func(c *Config) any { return &c.DownloadDir }, check: notEmpty},
	{Key: "downloading_dir", Help: "Unfinished files, or empty for Downloading next to your library", Profile: true, ptr: func(c *Config) any { return &c.DownloadingDir }},
	{Key: "quality", Help: "best for the highest there is, or only get one like 4k or 1080p", Profile: true, ptr: func(c *Config) any { return &c.Quality }, check: func(s string) error {
		_, err := ParseQuality(s)
		return err
	}},
	{Key: "hdr", Help: "yes, no or a list in order like dv, hdr10, or empty for either", Profile: true, ptr: func(c *Config) any { return &c.HDR }, check: func(s string) error {
		_, err := video.ParseHDR(s)
		return err
	}},
	{Key: "codecs", Help: "Preferred codecs in order, like av1, hevc, h264", Profile: true, ptr: func(c *Config) any { return &c.Codecs }, check: func(s string) error {
		_, err := video.ParseCodecs(s)
		return err
	}},
	{Key: "parallel", Help: "How many downloads run at once", ptr: func(c *Config) any { return &c.Parallel }, check: between(1, 20)},
	{Key: "priority", Help: "Episodes to finish before the rest of a show starts, 0 for none", Profile: true, ptr: func(c *Config) any { return &c.Priority }, check: between(0, 1000)},
	{Key: "audio_languages", Help: "Preferred audio in order, like en, ja", Profile: true, ptr: func(c *Config) any { return &c.Audio }, check: languages},
	{Key: "subtitle_languages", Help: "Preferred subtitles in order, like en", Profile: true, ptr: func(c *Config) any { return &c.Subtitles }, check: languages},
	{Key: "speed_limit", Help: "Shared by all downloads, like 10MB/s", ptr: func(c *Config) any { return &c.SpeedLimit }, check: func(s string) error {
		_, err := throttle.ParseRate(s)
		return err
	}},
	{Key: "speed_limit_hours", Help: "When the limit applies, like 08:00-23:00, or empty for always", ptr: func(c *Config) any { return &c.SpeedHours }, check: func(s string) error {
		_, err := throttle.ParseHours(s)
		return err
	}},
	{Key: "proxy", Help: "host:port, host:port:user:pass or a socks5/http URL", Secret: true, ptr: func(c *Config) any { return &c.Proxy }, check: func(s string) error {
		_, err := ParseProxy(s)
		return err
	}},
	{Key: "hook_timeout", Help: "Seconds a hook can run for", ptr: func(c *Config) any { return &c.HookTimeout }, check: between(1, 3600)},
	{Key: "sftp.host", Help: "Send finished files here", ptr: func(c *Config) any { return &c.SFTP.Host }},
	{Key: "sftp.port", Help: "Usually 22", ptr: func(c *Config) any { return &c.SFTP.Port }, check: between(1, 65535)},
	{Key: "sftp.user", Help: "SFTP user", ptr: func(c *Config) any { return &c.SFTP.User }},
	{Key: "sftp.password", Help: "Leave empty to use a key", Secret: true, ptr: func(c *Config) any { return &c.SFTP.Password }},
	{Key: "sftp.key_file", Help: "Private key, or leave empty for your SSH agent", ptr: func(c *Config) any { return &c.SFTP.KeyFile }},
	{Key: "sftp.host_key", Help: "Server fingerprint if it isn't in known_hosts", ptr: func(c *Config) any { return &c.SFTP.HostKey }},
	{Key: "sftp.path", Help: "Folder on the server", ptr: func(c *Config) any { return &c.SFTP.Path }},
}

func FindField(key string) (Field, error) {
	for _, f := range Fields {
		if f.Key == key {
			return f, nil
		}
	}
	return Field{}, fmt.Errorf("there's no setting called %q", key)
}

func (f Field) Get(c Config) string {
	switch p := f.ptr(&c).(type) {
	case *int:
		return strconv.Itoa(*p)
	case *string:
		return *p
	case *[]string:
		return strings.Join(*p, " ")
	}
	return ""
}

// Hide secrets
func (f Field) Show(c Config) string {
	if p, ok := f.ptr(&c).(*[]string); ok {
		var names []string
		for _, s := range *p {
			names = append(names, ServiceName(s))
		}
		return strings.Join(names, ", ")
	}
	v := f.Get(c)
	if !f.Secret || v == "" {
		return v
	}
	if len(v) < 12 {
		return "********"
	}
	return "********" + v[len(v)-4:]
}

func (f Field) Set(c *Config, v string) error {
	v = strings.TrimSpace(v)
	if f.check != nil && (v != "" || f.required()) {
		if err := f.check(v); err != nil {
			return err
		}
	}
	switch p := f.ptr(c).(type) {
	case *int:
		*p, _ = strconv.Atoi(v)
	case *string:
		*p = v
	case *[]string:
		*p = strings.Fields(v)
	}
	c.tidy()
	return nil
}

func (f Field) required() bool {
	switch f.Key {
	case "download_dir", "parallel", "priority", "hook_timeout", "sftp.port":
		return true
	}
	return false
}

func ParseQuality(q string) (int, error) {
	q = strings.ToLower(strings.TrimSpace(q))
	switch q {
	case "", "best":
		return 0, nil
	case "4k", "uhd":
		return 2160, nil
	}
	h, err := strconv.Atoi(strings.TrimSuffix(q, "p"))
	if err != nil || h < 100 || h > 9999 {
		return 0, fmt.Errorf("quality %q should be best, 4k or something like 1080p", q)
	}
	return h, nil
}

func checkServices(s string) error {
	for _, x := range strings.Fields(s) {
		u, err := url.Parse(x)
		if err != nil || u.Host == "" {
			return errors.New("that isn't an add-on URL, it should look like https://example.com/manifest.json")
		}
		switch u.Scheme {
		case "http", "https", "stremio":
		default:
			return errors.New("an add-on URL starts with https://, http:// or stremio://")
		}
	}
	return nil
}

func languages(s string) error {
	_, err := lang.Parse(s)
	return err
}

func notEmpty(s string) error {
	if s == "" {
		return errors.New("this can't be empty")
	}
	return nil
}

func between(lo, hi int) func(string) error {
	return func(s string) error {
		if n, err := strconv.Atoi(s); err != nil || n < lo || n > hi {
			return fmt.Errorf("pick a number from %d to %d", lo, hi)
		}
		return nil
	}
}
