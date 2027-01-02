package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestSaveLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "iris", "config.toml")
	t.Setenv("IRIS_CONFIG", p)
	c, err := Load()
	if err != nil || len(c.Missing()) != 2 {
		t.Fatalf("no file yet: %v, missing %v", err, c.Missing())
	}
	c.SearchKey, c.Services = "ndx_a", []Service{{URL: "http://media.local/key=SECRET/manifest.json"}, {"stremio://two.local", "tv"}}
	c.DownloadDir = "/lib"
	c.Mirrors = []Mirror{{Name: "nas", Type: SFTP, Host: "nas.local", Port: 22}, {Name: "b2", Type: S3, Bucket: "films"}}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	st, _ := os.Stat(p)
	if st.Mode().Perm() != 0o600 {
		t.Errorf("config is %v, keys need 0600", st.Mode().Perm())
	}
	got, err := Load()
	if err != nil || !reflect.DeepEqual(got, c) {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestUnknownSetting(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("IRIS_CONFIG", p)
	os.WriteFile(p, []byte("rdkey = 'x'\n"), 0o600)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "rdkey") {
		t.Errorf("typo not reported: %v", err)
	}
}

func TestParseProxy(t *testing.T) {
	for in, want := range map[string]string{
		"10.0.0.1:1080":           "socks5://10.0.0.1:1080",
		"10.0.0.1:1080:bob:pa:ss": "socks5://bob:pa%3Ass@10.0.0.1:1080",
		"http://10.0.0.1:8080":    "http://10.0.0.1:8080",
		"10.0.0.1:1080:bob":       "",
		"10.0.0.1":                "",
		"ftp://10.0.0.1:21":       "",
	} {
		u, err := ParseProxy(in)
		if want == "" {
			if err == nil {
				t.Errorf("%s should fail", in)
			}
			continue
		}
		if err != nil || u.String() != want {
			t.Errorf("%s: got %v, %v", in, u, err)
		}
	}
}

func TestProfiles(t *testing.T) {
	t.Setenv("IRIS_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	c := Default()
	for _, s := range [][2]string{{"quality", "4k"}, {"hdr", "yes"}, {"priority", "2"}} {
		if err := c.SetProfile("tv", s[0], s[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, s := range [][3]string{{"tv", "parallel", "2"}, {"tv", "search_key", "x"}, {"tv", "quality", "great"}, {"t v", "quality", "4k"}} {
		if err := c.SetProfile(s[0], s[1], s[2]); err == nil {
			t.Errorf("accepted %v", s)
		}
	}
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	got, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	p, err := got.With("tv")
	if err != nil || p.Quality != "4k" || p.HDR != "yes" || p.Priority != 2 || got.Quality != "best" || got.Priority != 1 {
		t.Errorf("%+v %v", p, err)
	}
}

func TestBadProfiles(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("IRIS_CONFIG", p)
	for body, want := range map[string]string{
		"[profiles.tv]\nqualty = '4k'":   "qualty",
		"[profiles.tv]\nparallel = 2":    "same for every download",
		"[profiles.tv]\nquality = 'big'": "profile tv",
	} {
		os.WriteFile(p, []byte(body), 0o600)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", body, err)
		}
	}
}

func TestHookSettings(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("IRIS_CONFIG", p)
	os.WriteFile(p, []byte("[hooks]\nfinish = ['x']"), 0o600)
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "finish") {
		t.Error(err)
	}
	os.WriteFile(p, []byte("hook_timeout = 5\n[hooks]\nqueue-finished = ['a', 'b']\n"), 0o600)
	if c, err := Load(); err != nil || len(c.Hooks["queue-finished"]) != 2 || c.HookTimeout != 5 {
		t.Errorf("%+v %v", c, err)
	}
}

func TestUnfinishedFolder(t *testing.T) {
	for in, want := range map[[2]string]string{
		{"/media/library", ""}:                  "/media/Downloading",
		{"/media/library", "/media/tmp"}:        "/media/tmp",
		{"/media/library", "/media/library2"}:   "/media/library2",
		{"/media/library", "/media/library"}:    "",
		{"/media/library", "/media/library/in"}: "",
		{"/media/Downloading", ""}:              "",
	} {
		got, err := Config{DownloadDir: in[0], DownloadingDir: in[1]}.Unfinished()
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%v: %q %v", in, got, err)
		}
	}
}

func TestOldSFTPSettings(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("IRIS_CONFIG", p)
	os.WriteFile(p, []byte("[sftp]\nhost = ''\nport = 22\n"), 0o600)
	if c, err := Load(); err != nil || len(c.Mirrors) != 0 {
		t.Errorf("empty: %+v %v", c.Mirrors, err)
	}
	os.WriteFile(p, []byte("[sftp]\nhost = 'nas'\nport = 2222\nuser = 'me'\npassword = 'pw'\nkey_file = '~/k'\nhost_key = 'SHA256:x'\npath = '/media'\n"), 0o600)
	want := []Mirror{{Name: "sftp", Type: SFTP, Host: "nas", Port: 2222, User: "me", Password: "pw", KeyFile: "~/k", HostKey: "SHA256:x", Path: "/media"}}
	// Once from the old section, then from the saved mirror
	for range 2 {
		c, err := Load()
		if err != nil || !reflect.DeepEqual(c.Mirrors, want) {
			t.Fatalf("%+v %v", c.Mirrors, err)
		}
		if err := c.Save(); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(p); strings.Contains(string(b), "[sftp]") {
		t.Errorf("kept the old section\n%s", b)
	}
}

func TestMirrors(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("IRIS_CONFIG", p)
	for body, want := range map[string]string{
		"type = 's3'\nbucket = 'x'":                                            "needs a name",
		"name = 'a b'\ntype = 's3'\nbucket = 'x'":                              "needs a name",
		"name = 'a'\ntype = 'ftp'":                                             "sftp or s3",
		"name = 'a'\ntype = 'sftp'":                                            "host is missing",
		"name = 'a'\ntype = 's3'":                                              "bucket is missing",
		"name = 'a'\ntype = 's3'\nbucket = 'x'\nendpoint = 'https://s3.com/x'": "leave the bucket off",
		"name = 'a'\ntype = 's3'\nbucket = 'x'\n[[mirrors]]\nname = 'a'":       "two with this name",
		"name = 'a'\ntype = 's3'\nbucket = 'x'\nsecret = 'x'":                  "mirrors.secret",
	} {
		os.WriteFile(p, []byte("[[mirrors]]\n"+body+"\n"), 0o600)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v", body, err)
		}
	}

	c := Config{Mirrors: []Mirror{{Name: "nas", Type: SFTP, Host: "a", Port: 22}, {Name: "b2", Type: S3, Bucket: "films"}}}
	old := c
	set := func(key, v string) error {
		f, err := FindField(key)
		if err == nil {
			err = f.Set(&c, v)
		}
		return err
	}
	if err := set("mirrors.b2.path", "media"); err != nil || c.Mirrors[1].Path != "media" || old.Mirrors[1].Path != "" {
		t.Errorf("%+v %+v %v", c.Mirrors, old.Mirrors, err)
	}
	for key, v := range map[string]string{"mirrors.nas.bucket": "x", "mirrors.gone.path": "x", "mirrors.b2.bucket": "", "mirrors.nas.port": "0", "mirrors.nas": "x", "sftp.host": "x"} {
		if err := set(key, v); err == nil {
			t.Errorf("%s = %q was allowed", key, v)
		}
	}
	for _, f := range c.Fields() {
		if strings.HasSuffix(f.Key, "secret_key") && !f.Secret {
			t.Error("shows the secret key")
		}
	}
}

func TestEndpoint(t *testing.T) {
	for in, want := range map[string]string{
		"": "", "s3.us-west-004.backblazeb2.com": "s3.us-west-004.backblazeb2.com",
		"https://abc.r2.cloudflarestorage.com/": "abc.r2.cloudflarestorage.com", "nas.local:9000": "nas.local:9000",
	} {
		if got, secure, err := ParseEndpoint(in); got != want || !secure || err != nil {
			t.Errorf("%q: %q %v %v", in, got, secure, err)
		}
	}
	if got, secure, err := ParseEndpoint("http://nas:9000"); got != "nas:9000" || secure || err != nil {
		t.Errorf("%q %v %v", got, secure, err)
	}
	for _, in := range []string{"https://s3.com/films", "ftp://x", "https://", "https://key:pass@s3.com"} {
		if _, _, err := ParseEndpoint(in); err == nil {
			t.Errorf("%q was allowed", in)
		}
	}
}

func TestSearchServer(t *testing.T) {
	f, err := FindField("search_url")
	if err != nil {
		t.Fatal(err)
	}
	c := Config{Services: []Service{{URL: "x"}}}
	for _, bad := range []string{"search.example.com", "ftp://x", "https://", "https://x/v1?api_key=1", "https://me:pw@x/v1"} {
		if f.Set(&c, bad) == nil {
			t.Errorf("%q was allowed", bad)
		}
	}
	if m := c.Missing(); len(m) != 1 {
		t.Errorf("Nomdex needs a key, missing %v", m)
	}
	c.SearchKey = "ndx_KEY"
	for in, want := range map[string]string{"": "ndx_KEY", Nomdex + "/": "ndx_KEY", "https://search.example.com/v1": ""} {
		c := c
		if err := f.Set(&c, in); err != nil || c.SearchKey != want || len(c.Missing()) != 0 {
			t.Errorf("%q: %v, key %q, missing %v", in, err, c.SearchKey, c.Missing())
		}
	}
}

// Keys for TMDB never get sent to Nomdex
func TestOldKeys(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("IRIS_CONFIG", p)
	for in, want := range map[string][2]string{
		"tmdb_token = 'OLD'\nrd_key = 'RD'":                                {Nomdex, ""},
		"search_key = 'eyJOLD'":                                            {Nomdex, ""},
		"search_key = 'OLD'\nsearch_url = 'https://api.themoviedb.org/3'":  {Nomdex, ""},
		"search_key = 'OLD'\nsearch_url = 'https://api.tmdb.org/3/'":       {Nomdex, ""},
		"search_key = 'ndx_NEW'\ntmdb_token = 'OLD'":                       {Nomdex, "ndx_NEW"},
		"search_key = 'MINE'\nsearch_url = 'https://x.example/v1'":         {"https://x.example/v1", "MINE"},
		"search_key = 'ndx_NEW'\nsearch_url = 'https://api.nomdex.org/v1'": {Nomdex, "ndx_NEW"},
	} {
		os.WriteFile(p, []byte(in), 0o600)
		c, err := Load()
		if err != nil || c.SearchURL != want[0] || c.SearchKey != want[1] {
			t.Errorf("%s: %q %q %v", in, c.SearchURL, c.SearchKey, err)
		}
		if err := c.Save(); err != nil {
			t.Error(err)
		}
		if b, _ := os.ReadFile(p); strings.Contains(string(b), "tmdb_token") || strings.Contains(string(b), "rd_key") || strings.Contains(string(b), "OLD") {
			t.Errorf("still there\n%s", b)
		}
		if again, err := Load(); err != nil || again.SearchURL != want[0] || again.SearchKey != want[1] {
			t.Errorf("%s: %q %q after saving, %v", in, again.SearchURL, again.SearchKey, err)
		}
	}
	f, _ := FindField("search_key")
	c := Default()
	if err := f.Set(&c, "eyJOLD"); err == nil || !strings.Contains(err.Error(), "nomdex.org/keys") {
		t.Error(err)
	}
	if err := f.Set(&c, "ndx_x"); err != nil || f.Set(&c, "") != nil || c.SearchKey != "" {
		t.Error(err, c.SearchKey)
	}
}

func TestServiceTypes(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("IRIS_CONFIG", p)
	// The plain list is how it used to be
	for in, want := range map[string][]Service{
		"services = ['https://a', 'https://b']":                                                      {{URL: "https://a"}, {URL: "https://b"}},
		"[[services]]\nurl = 'https://a'\nfor = 'films, TV'\n[[services]]\nurl = 'https://b'":        {{"https://a", "movies, tv"}, {URL: "https://b"}},
		"services = ['https://a', {url = 'https://b', for = 'shows'}, {url='https://c', for='all'}]": {{URL: "https://a"}, {"https://b", "tv"}, {URL: "https://c"}},
	} {
		os.WriteFile(p, []byte(in), 0o600)
		c, err := Load()
		if err != nil || !slices.Equal(c.Services, want) {
			t.Errorf("%s: %q %v", in, c.Services, err)
			continue
		}
		if err := c.Save(); err != nil {
			t.Fatal(err)
		}
		if c, err = Load(); err != nil || !slices.Equal(c.Services, want) {
			t.Errorf("saved as %q %v", c.Services, err)
		}
	}
	for in, want := range map[string]string{
		"services = [{url = 'https://a', types = 'tv'}]":  "types",
		"services = [{url = 'https://a', for = ['tv']}]":  "text in quotes",
		"services = [{for = 'tv'}]":                       "no url",
		"services = [{url = 'https://a', for = 'games'}]": "movies, tv",
		"services = [7]": "no url",
	} {
		os.WriteFile(p, []byte(in), 0o600)
		if _, err := Load(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", in, err)
		}
	}
	// Setting them all again keeps what they're for
	c := Config{Services: []Service{{"https://a", "tv"}, {URL: "https://b"}}}
	f, _ := FindField("services")
	if err := f.Set(&c, "https://b https://c https://a"); err != nil || !slices.Equal(c.Services, []Service{{URL: "https://b"}, {URL: "https://c"}, {"https://a", "tv"}}) {
		t.Errorf("%q %v", c.Services, err)
	}
	if got := f.Show(c); got != "b, c, a for TV shows" {
		t.Error(got)
	}
}
