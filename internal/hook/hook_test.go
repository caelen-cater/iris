package hook

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/nomdex"
)

func setup(t *testing.T, hooks map[string][]string) (config.Config, string) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	dir := t.TempDir()
	t.Setenv("IRIS_CONFIG", filepath.Join(dir, "config.toml"))
	c := config.Default()
	c.SearchKey, c.Proxy = "ndx_FAKE", "10.9.8.7:1080:bob:FAKE-PASS"
	c.Mirrors = []config.Mirror{{Name: "nas", Type: config.SFTP, Host: "nas", Password: "FAKE-SFTP"}, {Name: "b2", Type: config.S3, Bucket: "films", AccessKey: "FAKE-ACCESS", SecretKey: "FAKE-SECRET"}}
	c.Services = []config.Service{{URL: "https://addon.example/debrid=FAKE-ADDON-KEY|quality=1080p/manifest.json"}, {URL: "https://two.example/ZmFrZS1jb25maWctZm9yLXRlc3Rz/manifest.json"}}
	c.Hooks, c.HookTimeout = hooks, 1
	if err := c.Save(); err != nil {
		t.Fatal(err)
	}
	return c, dir
}

func TestDetailsArriveSafely(t *testing.T) {
	c, dir := setup(t, nil)
	title := `It's "$(touch ` + dir + `/pwned)" ; touch ` + dir + `/pwned & Co` + "\nTwo"
	d := For(nomdex.Media{Kind: nomdex.TV, ID: "sh0w0012", TMDB: 12, Title: title, Year: "1999"})
	d.Event, d.Season, d.Episode, d.Quality, d.Size, d.File = "finished", "0", "3", "1080p", 99, "/lib/$(x).mkv"
	out, err := Run(c, `printf '%s|' "$IRIS_EVENT" "$IRIS_TITLE" "$IRIS_YEAR" "$IRIS_TYPE" "$IRIS_ID" "$IRIS_TMDB_ID" "$IRIS_SEASON" "$IRIS_EPISODE" "$IRIS_QUALITY" "$IRIS_SIZE" "$IRIS_FILE" "$IRIS_ERROR"`, d)
	if err != nil || out != "finished|"+title+"|1999|tv|sh0w0012|12|0|3|1080p|99|/lib/$(x).mkv||" {
		t.Errorf("%q %v", out, err)
	}
	out, err = Run(c, "cat", d)
	var got Details
	if err != nil || json.Unmarshal([]byte(out), &got) != nil || got != d {
		t.Errorf("%s %v", out, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "pwned")); err == nil {
		t.Error("a title ran as a command")
	}
}

// Only names are printed, never values from the real environment
func TestKeysAndProxiesStayOut(t *testing.T) {
	c, _ := setup(t, nil)
	drop := map[string]string{
		"HTTPS_PROXY": "http://other", "all_proxy": "x", "T_KEY": "ndx_FAKE", "T_URL": "http://s/realdebrid=ndx_FAKE/x",
		"T_TUNNEL": "socks5://10.9.8.7:1080", "T_PASS": "FAKE-PASS", "T_SFTP": "FAKE-SFTP", "AWS_ACCESS_KEY_ID": "FAKE-ACCESS", "T_S3": "x FAKE-SECRET", "T_SEARCH": "ndx_FAKE",
		"T_ADDON": "FAKE-ADDON-KEY", "T_CONFIG": "x ZmFrZS1jb25maWctZm9yLXRlc3Rz",
	}
	for k, v := range drop {
		t.Setenv(k, v)
	}
	t.Setenv("T_KEEP", "me")
	t.Setenv("IRIS_ERROR", "old")
	seen := map[string]string{}
	for _, kv := range environ(c, Details{Event: "failed"}) {
		k, v, _ := strings.Cut(kv, "=")
		if _, twice := seen[k]; twice {
			t.Errorf("%s is set twice", k)
		}
		seen[k] = v
	}
	for k := range drop {
		if _, ok := seen[k]; ok {
			t.Errorf("%s got through", k)
		}
	}
	if seen["T_KEEP"] != "me" || seen["PATH"] == "" || seen["IRIS_ERROR"] != "" || seen["IRIS_EVENT"] != "failed" {
		t.Error("ordinary variables or details are wrong")
	}
	out, err := Run(c, `printf '%s ' "$IRIS_ERROR"; cat`, Details{Error: "bad url http://s/realdebrid=ndx_FAKE/"})
	if err != nil || strings.Contains(out, "ndx_FAKE") || strings.Count(out, "realdebrid=***") != 2 {
		t.Errorf("%q %v", out, err)
	}
}

func TestSlowHookIsStopped(t *testing.T) {
	c, dir := setup(t, nil)
	start := time.Now()
	_, err := Run(c, "(sleep 2; touch "+dir+"/late) & sleep 20", Details{})
	if err == nil || !strings.Contains(err.Error(), "longer than 1s") || time.Since(start) > 3*time.Second {
		t.Errorf("%v after %v", err, time.Since(start))
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "late")); err == nil {
		t.Error("something it started kept running")
	}
}

func TestLaunchedProgramKeepsRunning(t *testing.T) {
	c, dir := setup(t, nil)
	start := time.Now()
	if _, err := Run(c, "(sleep 0.4; echo hello; touch "+dir+"/late) &", Details{}); err != nil || time.Since(start) > 350*time.Millisecond {
		t.Errorf("%v after %v", err, time.Since(start))
	}
	time.Sleep(700 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "late")); err != nil {
		t.Error("player closed with the hook")
	}
}

func TestFailuresWarnAndCarryOn(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	add := "echo $IRIS_EVENT >> " + log
	setup(t, map[string][]string{
		"started":  {"sleep 0.2; " + add},
		"finished": {"printf 'one\ntwo ndx_FAKE\n' >&2; exit 3", "sleep 9", add},
	})
	var mu sync.Mutex
	var warned []string
	r := New(func(s string) { mu.Lock(); warned = append(warned, s); mu.Unlock() })
	start := time.Now()
	r.Fire(Details{Event: "started", ID: "sh0w0001"})
	r.Fire(Details{Event: "finished", ID: "sh0w0001"})
	r.Fire(Details{Event: "ready", ID: "sh0w0001"})
	if time.Since(start) > 50*time.Millisecond {
		t.Error("held up the download")
	}
	r.Wait()
	b, _ := os.ReadFile(log)
	if string(b) != "started\nfinished\n" {
		t.Errorf("ran %q", b)
	}
	all := strings.Join(warned, "\n")
	if len(warned) != 2 || strings.Count(all, "\n") != 1 || !strings.Contains(warned[0], "exit status 3, two ***") || !strings.Contains(warned[1], "longer than 1s") || strings.Contains(all, "ndx_FAKE") {
		t.Fatalf("%q", warned)
	}
	if r.Warning() != warned[1] {
		t.Error("latest warning isn't kept")
	}
}

func TestOffDoesNothing(t *testing.T) {
	var r *Runner
	r.Fire(Details{Event: "started"})
	r.Wait()
	if r.Warning() != "" || r.Swap(nil) != nil {
		t.Error("nil runner should be quiet")
	}
}
