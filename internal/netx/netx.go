package netx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/caelen-cater/iris/internal/config"
)

// How Iris names itself everywhere, set once at the start
var userAgent = "Iris/dev"

func SetVersion(v string) { userAgent = "Iris/" + v }

func UserAgent() string { return userAgent }

func Client(proxy string) (*http.Client, error) { return client(proxy, 45*time.Second) }

// Uploader waits longer, putting a big file together takes a while
func Uploader(proxy string) (*http.Client, error) { return client(proxy, 5*time.Minute) }

func client(proxy string, answer time.Duration) (*http.Client, error) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = answer
	if proxy != "" {
		u, err := config.ParseProxy(proxy)
		if err != nil {
			return nil, err
		}
		t.Proxy = http.ProxyURL(u)
	}
	return &http.Client{Transport: traced{t}}, nil
}

// Remove URLs from errors, they can have keys in them
func Scrub(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("request failed: %w", ue.Err)
	}
	return err
}

// Refused is an answer that isn't the file or list asked for
type Refused struct {
	Host   string
	Code   int
	Status string
}

func Refuse(res *http.Response) error {
	return Refused{res.Request.URL.Hostname(), res.StatusCode, res.Status}
}

func (e Refused) Blocked() bool {
	switch e.Code {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusTooManyRequests, http.StatusUnavailableForLegalReasons:
		return true
	}
	return false
}

func (e Refused) Gone() bool { return e.Code == http.StatusNotFound || e.Code == http.StatusGone }

func (e Refused) Error() string {
	switch {
	case e.Blocked():
		return fmt.Sprintf("blocked by %s (%s)", e.Host, e.Status)
	case e.Gone():
		return fmt.Sprintf("it's gone from %s (%s)", e.Host, e.Status)
	}
	return fmt.Sprintf("%s returned %s", e.Host, e.Status)
}

// Connection problems only, not bad responses
func Offline(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

// Retry while offline
func Keep(ctx context.Context, patience time.Duration, fn func() error) error {
	start, wait := time.Now(), time.Second
	for {
		err := fn()
		if err == nil || !Offline(err) || time.Since(start)+wait > patience {
			return err
		}
		if !Sleep(ctx, wait) {
			return ctx.Err()
		}
		wait = min(wait*2, 15*time.Second)
	}
}

func Sleep(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return true
	}
}
