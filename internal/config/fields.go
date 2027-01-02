package config

import (
	"cmp"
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
	{Key: "search_key", Help: "Your key from nomdex.org/keys, or the key for your own search server", Secret: true, ptr: func(c *Config) any { return &c.SearchKey }},
	{Key: "search_url", Help: "Where searches go, Nomdex or a server that's compatible with it", ptr: func(c *Config) any { return &c.SearchURL }, check: checkSearch},
	{Key: "services", Help: "Stremio add-on URLs to look for media on, tried in order", ptr: func(c *Config) any { return &c.Services }, check: checkServices},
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
}

func FindField(key string) (Field, error) {
	for _, f := range Fields {
		if f.Key == key {
			return f, nil
		}
	}
	if rest, ok := strings.CutPrefix(key, "mirrors."); ok {
		name, sub, _ := strings.Cut(rest, ".")
		for _, p := range parts {
			if p.key == sub {
				return p.field(name), nil
			}
		}
	}
	switch key {
	case "tmdb_token":
		return Field{}, errors.New("tmdb_token is gone, searches use Nomdex now, so set search_key to your key from nomdex.org/keys")
	case "rd_key":
		return Field{}, errors.New("rd_key is gone, use an add-on that has your debrid key in its URL")
	}
	if strings.HasPrefix(key, "sftp.") {
		return Field{}, errors.New("SFTP is a mirror now, set it up with: iris mirrors add <name>")
	}
	return Field{}, fmt.Errorf("there's no setting called %q", key)
}

func (f Field) Get(c Config) string {
	switch p := f.ptr(&c).(type) {
	case *int:
		return strconv.Itoa(*p)
	case *string:
		return *p
	case *[]Service:
		var urls []string
		for _, s := range *p {
			urls = append(urls, s.URL)
		}
		return strings.Join(urls, " ")
	}
	return ""
}

// Hide secrets
func (f Field) Show(c Config) string {
	if p, ok := f.ptr(&c).(*[]Service); ok {
		var names []string
		for _, s := range *p {
			if s.For == "" {
				names = append(names, s.Name())
			} else {
				names = append(names, s.Name()+" for "+s.What())
			}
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
	if f.Key == "search_key" && v != "" && c.OnNomdex() {
		if err := checkKey(v); err != nil {
			return err
		}
	}
	if f.Key == "search_url" {
		v = cmp.Or(v, Nomdex)
		// Never send a key to a server it isn't for
		if searchHost(v) != searchHost(c.SearchURL) {
			c.SearchKey = ""
		}
	}
	switch p := f.ptr(c).(type) {
	case nil:
		return errors.New("there's no mirror with that setting, see: iris mirrors")
	case *int:
		*p, _ = strconv.Atoi(v)
	case *string:
		*p = v
	case *[]Service:
		var all []Service
		for _, u := range strings.Fields(v) {
			s := Service{URL: u}
			// Keep what it's for
			if i := c.Service(u); i >= 0 {
				s = c.Services[i]
			}
			all = append(all, s)
		}
		*p = all
	}
	c.tidy()
	return nil
}

func (f Field) required() bool {
	switch f.Key {
	case "download_dir", "parallel", "priority", "hook_timeout":
		return true
	}
	return strings.HasPrefix(f.Key, "mirrors.") && (strings.HasSuffix(f.Key, ".host") || strings.HasSuffix(f.Key, ".port") || strings.HasSuffix(f.Key, ".bucket"))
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

func checkKey(s string) error {
	if !strings.HasPrefix(s, "ndx_") {
		return errors.New("that isn't a Nomdex key, they start with ndx_, get one from nomdex.org/keys")
	}
	return nil
}

func checkSearch(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return errors.New("that isn't a search server, it should look like https://search.example.com/v1")
	}
	if u.User != nil || u.RawQuery != "" {
		return errors.New("leave the key out of the address, it goes in search_key")
	}
	return nil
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
