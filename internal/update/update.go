package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/mod/semver"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/netx"
)

const (
	latest    = "/repos/caelen-cater/iris/releases/latest"
	checksums = "checksums.txt"
)

var ErrNone = errors.New("there are no releases yet")

type Release struct {
	Version string
	Name    string
	// Empty if there's no build for this computer
	URL  string
	Size int64
	// List of checksums for every file
	Sums string
}

type Client struct {
	Base string
	HTTP *http.Client
	Exe  string
}

func New(proxy string) (Client, error) {
	h, err := netx.Client(proxy)
	if err != nil {
		return Client{}, err
	}
	exe, err := os.Executable()
	return Client{Base: "https://api.github.com", HTTP: h, Exe: exe}, err
}

func suffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

// Accept tags with or without the v
func tag(v string) string { return "v" + strings.TrimPrefix(v, "v") }

// Newer treats a build without a version as old
func Newer(version, than string) bool { return semver.Compare(tag(version), tag(than)) > 0 }

func (c Client) get(ctx context.Context, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", netx.UserAgent())
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, netx.Scrub(err)
	}
	return res, nil
}

func (c Client) Latest(ctx context.Context) (Release, error) {
	res, err := c.get(ctx, c.Base+latest)
	if err != nil {
		return Release{}, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return Release{}, ErrNone
	default:
		return Release{}, netx.Refuse(res)
	}
	var x struct {
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
			Size int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.NewDecoder(res.Body).Decode(&x); err != nil {
		return Release{}, fmt.Errorf("reading the release: %w", err)
	}
	if !semver.IsValid(tag(x.Tag)) {
		return Release{}, fmt.Errorf("the latest release is tagged %q, which isn't a version", x.Tag)
	}
	r := Release{Version: strings.TrimPrefix(x.Tag, "v"), Name: "iris-" + runtime.GOOS + "-" + runtime.GOARCH + suffix()}
	for _, a := range x.Assets {
		switch a.Name {
		case r.Name:
			r.URL, r.Size = a.URL, a.Size
		case checksums:
			r.Sums = a.URL
		}
	}
	return r, nil
}

// Update to the latest release if it's newer
func (c Client) Update(ctx context.Context, current string) (version string, updated bool, err error) {
	r, err := c.Latest(ctx)
	if err != nil || !Newer(r.Version, current) {
		return r.Version, false, err
	}
	err = c.apply(ctx, r)
	return r.Version, err == nil, err
}

func (c Client) apply(ctx context.Context, r Release) error {
	if r.URL == "" {
		return fmt.Errorf("%s has no build for %s %s yet, try again in a few minutes", r.Version, runtime.GOOS, runtime.GOARCH)
	}
	if r.Sums == "" {
		return fmt.Errorf("%s has no %s to check the download against, nothing was changed", r.Version, checksums)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	want, err := c.checksum(ctx, r)
	if err != nil {
		return err
	}
	exe, err := filepath.EvalSymlinks(c.Exe)
	if err != nil {
		return err
	}
	st, err := os.Stat(exe)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(exe), ".iris-*"+suffix())
	if errors.Is(err, fs.ErrPermission) {
		if runtime.GOOS == "windows" {
			return fmt.Errorf("can't write to %s, run it again as administrator", filepath.Dir(exe))
		}
		return fmt.Errorf("can't write to %s, run: sudo %s update", filepath.Dir(exe), exe)
	}
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err := errors.Join(c.fetch(ctx, r, want, f), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Chmod(f.Name(), st.Mode().Perm()); err != nil {
		return err
	}
	// Make sure it runs before replacing anything
	out, err := exec.CommandContext(ctx, f.Name(), "--version").Output()
	if err != nil {
		return fmt.Errorf("%s doesn't run on this computer, kept %s: %w", r.Version, exe, err)
	}
	if w := strings.Fields(string(out)); len(w) == 0 || tag(w[len(w)-1]) != tag(r.Version) {
		return fmt.Errorf("the download for %s says it's %q, nothing was changed", r.Version, strings.TrimSpace(string(out)))
	}
	return swap(f.Name(), exe)
}

// Look up the published checksum for this computer's build
func (c Client) checksum(ctx context.Context, r Release) (string, error) {
	res, err := c.get(ctx, r.Sums)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", netx.Refuse(res)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return "", netx.Scrub(err)
	}
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) == 2 && strings.TrimPrefix(f[1], "*") == r.Name && len(f[0]) == sha256.Size*2 {
			return strings.ToLower(f[0]), nil
		}
	}
	return "", fmt.Errorf("%s for %s doesn't list %s, nothing was changed", checksums, r.Version, r.Name)
}

func (c Client) fetch(ctx context.Context, r Release, want string, to io.Writer) error {
	res, err := c.get(ctx, r.URL)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return netx.Refuse(res)
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(to, h), io.LimitReader(res.Body, r.Size+1))
	if err != nil {
		return netx.Scrub(err)
	}
	if n != r.Size || want != hex.EncodeToString(h.Sum(nil)) {
		return errors.New("the download doesn't match its published checksum, nothing was changed")
	}
	return nil
}

func swap(from, to string) error {
	if runtime.GOOS != "windows" {
		return os.Rename(from, to)
	}
	// Windows can move a running program but not replace it
	old := to + ".old"
	os.Remove(old)
	if err := os.Rename(to, old); err != nil {
		return err
	}
	if err := os.Rename(from, to); err != nil {
		return errors.Join(err, os.Rename(old, to))
	}
	return nil
}

// Check at most once a day, empty if there's nothing newer
func (c Client) Check(ctx context.Context, current string) string {
	if !semver.IsValid(tag(current)) {
		return ""
	}
	d, err := config.StateDir()
	if err != nil {
		return ""
	}
	p := filepath.Join(d, "update.json")
	var seen struct {
		Latest string    `json:"latest"`
		At     time.Time `json:"at"`
	}
	if b, err := os.ReadFile(p); err == nil {
		json.Unmarshal(b, &seen)
	}
	if time.Since(seen.At) > 24*time.Hour {
		r, err := c.Latest(ctx)
		if errors.Is(ctx.Err(), context.Canceled) {
			return ""
		}
		if err == nil && r.URL != "" && r.Sums != "" {
			seen.Latest = r.Version
		}
		seen.At = time.Now()
		if b, err := json.Marshal(seen); err == nil && os.WriteFile(p+".tmp", b, 0o600) == nil {
			os.Rename(p+".tmp", p)
		}
	}
	if Newer(seen.Latest, current) {
		return seen.Latest
	}
	return ""
}

// Wait until the program on disk changes, false if stopped first
func Replaced(ctx context.Context, exe string, every time.Duration) bool {
	was, err := os.Stat(exe)
	if err != nil {
		return false
	}
	for netx.Sleep(ctx, every) {
		now, err := os.Stat(exe)
		if err == nil && (now.Size() != was.Size() || !now.ModTime().Equal(was.ModTime())) {
			return true
		}
	}
	return false
}
