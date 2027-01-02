package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	bt "github.com/anacrolix/torrent"

	"github.com/caelen-cater/iris/internal/library"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/throttle"
)

type Options struct {
	// Only resume files started for the same request
	For string
	// Name for the stream, so the same one can be picked to resume
	Stream string
	// Total is -1 if unknown, the first call says where it starts from
	Progress func(file string, done, total int64)
	// Called before each retry
	Waiting func(error)
	// Called with the file name behind any redirects
	Named func(string)
	// Last look at the finished file
	Check func(file string) error
}

type Getter struct {
	HTTP *http.Client
	// Gap between tries, doubles up to MaxWait
	Wait, MaxWait time.Duration
	// Silence allowed before reconnecting
	Stall time.Duration
	// Time offline before giving up
	Patience time.Duration
	Limit    *throttle.Limiter
	// How long to look for someone sharing a torrent, and to wait if they all go quiet
	Meet, Quiet time.Duration
	// Gap between tries while nobody is connected
	Again time.Duration
	// Torrents connect through this, HTTP already has it
	Proxy *url.URL
	// Change how torrents connect, for tests
	Swarm func(*bt.ClientConfig)
}

func New(c *http.Client) Getter {
	return Getter{HTTP: c, Wait: time.Second, MaxWait: 20 * time.Second, Stall: 45 * time.Second, Patience: 30 * time.Minute, Limit: throttle.Shared,
		Meet: 2 * time.Minute, Quiet: 5 * time.Minute, Again: 5 * time.Second}
}

var ErrStalled = errors.New("download stalled")

// Permanent refusal
type refused struct{ error }

// Error worth a few retries
type answered struct{ error }

func (e refused) Unwrap() error  { return e.error }
func (e answered) Unwrap() error { return e.error }

// Download from start to finish under the real name, resuming if there's an unfinished one
func (g Getter) Fetch(ctx context.Context, rawURL, base string, o Options) (string, error) {
	// Can't carry on from half a torrent
	if m, ok := read(base); ok && m.Torrent != "" {
		Discard(base)
	}
	best, _ := resumable(base, o.For)
	gained, wait, answers := time.Now(), g.Wait, 0
	for {
		err := g.attempt(ctx, rawURL, base, o, func(file string, done, total int64) {
			// Only count new progress
			if done > best {
				best, gained, wait, answers = done, time.Now(), g.Wait, 0
			}
			if o.Progress != nil {
				o.Progress(file, done, total)
			}
		})
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		var no refused
		if errors.As(err, &no) {
			return "", no.error
		}
		var a answered
		if errors.As(err, &a) {
			if answers++; answers >= 5 {
				return "", a.error
			}
		}
		if time.Since(gained)+wait > g.Patience {
			return "", err
		}
		if o.Waiting != nil {
			o.Waiting(err)
		}
		if !netx.Sleep(ctx, wait) {
			return "", ctx.Err()
		}
		wait = min(wait*2, g.MaxWait)
	}
	return finish(base, o)
}

type Info struct {
	Size int64 // -1 if unknown
	Ext  string
}

// Read the size and format without downloading the file
func (g Getter) Probe(ctx context.Context, rawURL string) (Info, error) {
	in := Info{Size: -1}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return in, errors.New("service gave an invalid stream URL")
	}
	req.Header.Set("User-Agent", netx.UserAgent())
	req.Header.Set("Range", "bytes=0-188")
	res, err := g.HTTP.Do(req)
	if err != nil {
		return in, netx.Scrub(err)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		in.Size = res.ContentLength
	case http.StatusPartialContent:
		var a, b int64
		if _, err := fmt.Sscanf(res.Header.Get("Content-Range"), "bytes %d-%d/%d", &a, &b, &in.Size); err != nil {
			in.Size = -1
		}
	default:
		return in, netx.Refuse(res)
	}
	head, err := io.ReadAll(io.LimitReader(res.Body, 189))
	if err != nil {
		return in, err
	}
	if in.Ext = library.Sniff(head); in.Ext == "" {
		return in, library.ErrNotVideo
	}
	return in, nil
}

func (g Getter) attempt(ctx context.Context, rawURL, base string, o Options, p func(file string, done, total int64)) error {
	have, old := resumable(base, o.For)
	if have > 0 && have == old.Size {
		return nil
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	req, err := http.NewRequestWithContext(ctx, "GET", rawURL, nil)
	if err != nil {
		return refused{errors.New("service gave an invalid stream URL")}
	}
	req.Header.Set("User-Agent", netx.UserAgent())
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	res, err := g.HTTP.Do(req)
	if err != nil {
		if err = netx.Scrub(err); netx.Offline(err) || errors.Is(err, context.Canceled) {
			return err
		}
		return answered{err}
	}
	defer res.Body.Close()

	if o.Named != nil {
		o.Named(path.Base(res.Request.URL.Path))
	}
	now := meta{Size: -1, ETag: res.Header.Get("ETag"), Ext: old.Ext, For: o.For, Stream: o.Stream}
	switch res.StatusCode {
	case http.StatusOK:
		have = 0
		now.Size = res.ContentLength
	case http.StatusPartialContent:
		var start, end int64
		if _, err := fmt.Sscanf(res.Header.Get("Content-Range"), "bytes %d-%d/%d", &start, &end, &now.Size); err != nil ||
			start != have || now.Size != old.Size || now.ETag != old.ETag {
			Discard(base)
			return answered{errors.New("file changed on the server")}
		}
	case http.StatusRequestedRangeNotSatisfiable:
		Discard(base)
		return answered{errors.New("file changed on the server")}
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusGone, http.StatusUnavailableForLegalReasons:
		return refused{netx.Refuse(res)}
	default:
		return answered{netx.Refuse(res)}
	}
	if ct := res.Header.Get("Content-Type"); strings.HasPrefix(ct, "text/html") || strings.HasPrefix(ct, "application/json") {
		return refused{library.ErrNotVideo}
	}

	stall := time.AfterFunc(g.Stall, func() { cancel(ErrStalled) })
	defer stall.Stop()
	// Read enough to tell the format
	var head []byte
	if have == 0 {
		head = make([]byte, 189)
		n, err := io.ReadFull(res.Body, head)
		head = head[:n]
		if now.Ext = library.Sniff(head); now.Ext == "" {
			if context.Cause(ctx) == ErrStalled {
				return ErrStalled
			}
			if err != nil && int64(n) != now.Size {
				return fmt.Errorf("connection dropped: %w", err)
			}
			return refused{library.ErrNotVideo}
		}
		if last, ok := read(base); ok && last.Ext != now.Ext {
			Discard(base)
		}
	}
	file := base + now.Ext
	f, err := os.OpenFile(file, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return refused{err}
	}
	defer f.Close()
	if err := f.Truncate(have); err != nil {
		return refused{err}
	}
	if _, err := f.Seek(have, io.SeekStart); err != nil {
		return refused{err}
	}
	if err := now.write(base); err != nil {
		return refused{err}
	}
	p(file, have, now.Size)
	if _, err := f.Write(head); err != nil {
		return refused{err}
	}
	have += int64(len(head))

	buf := make([]byte, 256<<10)
	for {
		size := len(buf)
		if g.Limit != nil {
			size = g.Limit.Chunk(size)
		}
		n, rerr := res.Body.Read(buf[:size])
		if n > 0 {
			// Waiting for our own limit isn't a stall
			stall.Stop()
			if g.Limit != nil {
				if err := g.Limit.Wait(ctx, n); err != nil {
					return err
				}
			}
			stall.Reset(g.Stall)
			if _, err := f.Write(buf[:n]); err != nil {
				return refused{err}
			}
			have += int64(n)
			p(file, have, now.Size)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if context.Cause(ctx) == ErrStalled {
				return ErrStalled
			}
			return fmt.Errorf("connection dropped: %w", rerr)
		}
	}
	if now.Size >= 0 && have != now.Size {
		return fmt.Errorf("connection dropped at %d of %d bytes", have, now.Size)
	}
	if err := f.Sync(); err != nil {
		return refused{err}
	}
	return f.Close()
}
