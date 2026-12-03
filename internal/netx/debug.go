package netx

import (
	"fmt"
	"mime"
	"net/http"
	"sync/atomic"
	"time"
)

var debug atomic.Pointer[func(string)]

// Debug sets where connection details go, or nil for nowhere
func Debug(show func(string)) {
	if show == nil {
		debug.Store(nil)
		return
	}
	debug.Store(&show)
}

func Debugf(format string, v ...any) {
	if show := debug.Load(); show != nil {
		(*show)(fmt.Sprintf(format, v...))
	}
}

// Only show the site, paths and headers can have keys in them
type traced struct{ http.RoundTripper }

func (t traced) RoundTrip(req *http.Request) (*http.Response, error) {
	start := time.Now()
	res, err := t.RoundTripper.RoundTrip(req)
	took := time.Since(start).Round(time.Millisecond)
	if err != nil {
		Debugf("%s %s failed after %s: %v", req.Method, req.URL.Host, took, err)
		return res, err
	}
	size := "unknown size"
	if res.ContentLength >= 0 {
		size = fmt.Sprintf("%d bytes", res.ContentLength)
	}
	kind, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if kind == "" {
		kind = "unknown type"
	}
	Debugf("%s %s gave %d %s, %s, %s, in %s", req.Method, req.URL.Host, res.StatusCode, http.StatusText(res.StatusCode), kind, size, took)
	return res, err
}
