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

func Client(proxy string) (*http.Client, error) {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = 45 * time.Second
	if proxy != "" {
		u, err := config.ParseProxy(proxy)
		if err != nil {
			return nil, err
		}
		t.Proxy = http.ProxyURL(u)
	}
	return &http.Client{Transport: traced{t}}, nil
}

// Remove URLs from errors, they contain the RD key
func Scrub(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("request failed: %w", ue.Err)
	}
	return err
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
