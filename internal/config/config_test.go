package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSaveLoad(t *testing.T) {
	p := filepath.Join(t.TempDir(), "iris", "config.toml")
	t.Setenv("IRIS_CONFIG", p)
	c, err := Load()
	if err != nil || len(c.Missing()) != 3 {
		t.Fatalf("no file yet: %v, missing %v", err, c.Missing())
	}
	c.TMDBToken, c.RDKey, c.ServiceURL = "a", "b", "http://media.local"
	c.DownloadDir = "/lib"
	c.SFTP.Host = "nas"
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
