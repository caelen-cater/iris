package download

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	alog "github.com/anacrolix/log"
	bt "github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
	"golang.org/x/time/rate"

	"github.com/caelen-cater/iris/internal/library"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/torrent"
)

var ErrNobody = errors.New("nobody is sharing it")

const (
	// How far ahead to download, bigger is faster but less in order
	ahead = 64 << 20
	// Upload speed while downloading
	upload = 1 << 20
	// Gap between writing down how much is safe on disk
	save = 10 * time.Second
)

// Swarm is a connection to everyone sharing one torrent
type swarm struct {
	*bt.Client
	*bt.Torrent
	down *rate.Limiter
	file *bt.File
}

func (g Getter) join(ctx context.Context, t torrent.Torrent) (*swarm, error) {
	c := bt.NewDefaultClientConfig()
	c.HTTPUserAgent, c.ExtendedHandshakeClientVersion, c.UpnpID = netx.UserAgent(), netx.UserAgent(), netx.UserAgent()
	c.Bep20 = "-IR0001-"
	c.Logger, c.Slogger = alog.NewLogger("iris").WithFilterLevel(alog.Disabled), slog.New(slog.DiscardHandler)
	c.ListenPort = 0
	// Stop it from leaving a database in the current folder
	c.DefaultStorage = storage.NewFileWithCompletion("", storage.NewMapPieceCompletion())
	// Leave the router alone, and don't use the servers it needs to work in browsers
	c.NoDefaultPortForwarding, c.DisableWebtorrent = true, true
	s := &swarm{down: rate.NewLimiter(rate.Inf, 1<<20)}
	c.UploadRateLimiter, c.DownloadRateLimiter = rate.NewLimiter(upload, 1<<20), s.down
	if g.Swarm != nil {
		g.Swarm(c)
	}
	var proxy *proxied
	if g.Proxy != nil {
		proxy = through(g.Proxy, c)
	}
	var err error
	if s.Client, err = bt.NewClient(c); err != nil {
		return nil, err
	}
	if proxy != nil {
		if t.Trackers, err = proxy.start(ctx, s.Client, t.Trackers); err != nil {
			s.Client.Close()
			return nil, err
		}
	}
	// Let it finish starting, it can forget to ask the trackers otherwise
	netx.Sleep(ctx, 50*time.Millisecond)
	known := &people{seen: map[string]bool{}}
	s.AddDialer(known)
	netx.Debugf("torrent %s, asking %d trackers", t.Hash, len(t.Trackers))
	var tiers [][]string
	for _, x := range t.Trackers {
		tiers = append(tiers, []string{x})
	}
	s.Torrent, _, err = s.AddTorrentSpec(&bt.TorrentSpec{
		AddTorrentOpts: bt.AddTorrentOpts{InfoHash: metainfo.NewHashFromHex(t.Hash), DeferStorageOpen: true},
		Trackers:       tiers,
	})
	if err != nil {
		s.Client.Close()
		return nil, err
	}
	go known.again(s, g.Again)
	select {
	case <-s.GotInfo():
	case <-ctx.Done():
		err = ctx.Err()
	case <-time.After(g.Meet):
		err = ErrNobody
		if proxy != nil && !proxy.udp {
			err = errFewer
		}
	}
	if err == nil {
		var fs []torrent.File
		for _, f := range s.Files() {
			fs = append(fs, torrent.File{Path: f.Path(), Size: f.Length()})
		}
		var i int
		if i, err = t.Pick(fs); err == nil {
			s.file = s.Files()[i]
		}
	}
	if err != nil {
		s.Client.Close()
		return nil, err
	}
	return s, nil
}

// People remembers everyone it tried to connect to, the library forgets them if they say no once
type people struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (p *people) DialerNetwork() string { return "tcp" }

func (p *people) Dial(_ context.Context, addr string) (net.Conn, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen[addr] = true
	return nil, errors.ErrUnsupported
}

// Try everyone again while nobody is connected
func (p *people) again(s *swarm, gap time.Duration) {
	for {
		select {
		case <-s.Client.Closed():
			return
		case <-time.After(gap):
		}
		if st := s.Torrent.Stats(); st.ActivePeers+st.HalfOpenPeers+st.PendingPeers > 0 {
			continue
		}
		p.mu.Lock()
		var all []bt.PeerInfo
		for a := range p.seen {
			all = append(all, bt.PeerInfo{Addr: bt.StringAddr(a)})
		}
		p.mu.Unlock()
		s.AddPeers(all)
	}
}

// Look finds the size and format without downloading the file
func (g Getter) Look(ctx context.Context, t torrent.Torrent) (Info, error) {
	s, err := g.join(ctx, t)
	if err != nil {
		return Info{Size: -1}, err
	}
	defer s.Client.Close()
	return Info{Size: s.file.Length(), Ext: extension(s.file.Path())}, nil
}

func extension(name string) string {
	switch e := strings.ToLower(path.Ext(name)); e {
	case ".m4v", ".mov":
		return ".mp4"
	case ".webm":
		return ".mkv"
	default:
		return e
	}
}

// Torrent downloads one file from the people sharing it, in order like Fetch
func (g Getter) Torrent(ctx context.Context, t torrent.Torrent, base string, o Options) (string, error) {
	old, ok := read(base)
	if ok && (old.For != o.For || (!old.Done && old.Torrent != t.Hash)) {
		discard(base)
		old = meta{}
	}
	if !old.Done && (old.Have == 0 || old.Have < old.Size) {
		if err := g.gather(ctx, t, base, old, o); err != nil {
			if m, ok := read(base); ok && m.Have == 0 {
				discard(base)
			}
			return "", err
		}
	}
	return finish(base, o)
}

func (g Getter) gather(ctx context.Context, t torrent.Torrent, base string, old meta, o Options) (err error) {
	s, err := g.join(ctx, t)
	if err != nil {
		return err
	}
	defer s.Client.Close()
	now := meta{Size: s.file.Length(), Ext: extension(s.file.Path()), For: o.For, Stream: o.Stream, Torrent: t.Hash}
	if o.Named != nil {
		o.Named(path.Base(s.file.Path()))
	}
	file := base + now.Ext
	if st, err := os.Stat(file); err == nil && old.Size == now.Size && old.Ext == now.Ext && st.Size() >= old.Have {
		now.Have = old.Have
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	// Nothing can still be writing to it
	defer func() {
		s.Client.Close()
		f.Close()
	}()
	// Anything past this came early and wasn't written down
	if err := f.Truncate(now.Have); err != nil {
		return err
	}
	if err := now.write(base); err != nil {
		return err
	}

	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	disk := &store{f: f, from: s.file.Offset(), size: now.Size, have: now.Have, broken: func(err error) { stop(err) }}
	s.SetOnWriteChunkError(func(err error) { stop(err) })
	if err := s.OpenStorage(ctx, disk); err != nil {
		return err
	}
	in := s.file.NewReader()
	defer in.Close()
	in.SetContext(ctx)
	in.SetReadahead(ahead)
	if _, err := in.Seek(now.Have, io.SeekStart); err != nil {
		return err
	}
	go g.watch(ctx, s, stop)

	note := func() error {
		if err := f.Sync(); err != nil {
			return err
		}
		return now.write(base)
	}
	started, saved := now.Have, time.Now()
	if o.Progress != nil {
		o.Progress(file, now.Have, now.Size)
	}
	buf := make([]byte, 256<<10)
	for now.Have < now.Size {
		size := len(buf)
		if g.Limit != nil {
			size = g.Limit.Chunk(size)
		}
		n, rerr := in.Read(buf[:size])
		if now.Have == 0 && n > 0 && library.Sniff(buf[:n]) == "" {
			return library.ErrNotVideo
		}
		if n > 0 {
			now.Have += int64(n)
			if o.Progress != nil {
				o.Progress(file, now.Have, now.Size)
			}
			if g.Limit != nil {
				rerr = errors.Join(rerr, g.Limit.Wait(ctx, n))
			}
		}
		if time.Since(saved) > save {
			if err := note(); err != nil {
				return err
			}
			saved = time.Now()
		}
		// Reading what already arrived ignores a pause
		if rerr == nil {
			rerr = ctx.Err()
		}
		if rerr != nil && now.Have < now.Size {
			if now.Have > started {
				note()
			}
			why := context.Cause(ctx)
			switch {
			case why == nil:
				return rerr
			// Keep what's there and try again later
			case why == ErrNobody && now.Have > 0:
				return ErrStalled
			}
			return why
		}
	}
	return note()
}

// Keep to the speed limit and stop if nothing is arriving
func (g Getter) watch(ctx context.Context, s *swarm, stop context.CancelCauseFunc) {
	last, since := int64(0), time.Now()
	for {
		if g.Limit != nil {
			if r := g.Limit.Rate(); r > 0 {
				s.down.SetLimit(rate.Limit(r))
			} else {
				s.down.SetLimit(rate.Inf)
			}
		}
		st := s.Torrent.Stats()
		if got := st.BytesReadUsefulData.Int64(); got > last {
			last, since = got, time.Now()
		}
		if time.Since(since) > g.Quiet {
			stop(ErrNobody)
			return
		}
		if !netx.Sleep(ctx, time.Second) {
			return
		}
	}
}
