package download

import (
	"bytes"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/download/faketorrent"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/netx/fakeproxy"
	"github.com/caelen-cater/iris/internal/torrent"
)

// Nothing here can be reached without the proxy, the addresses and names are made up
func TestTorrentThroughProxy(t *testing.T) {
	const person = "10.9.9.1:6881"
	video := movie(2<<20 + 99)
	s := faketorrent.New(t, map[string][]byte{"film.mp4": video})
	s.Claim = person
	tracker, err := url.Parse(s.Tracker)
	if err != nil {
		t.Fatal(err)
	}
	type test struct {
		scheme, tracker, seen string
		noUDP                 bool
	}
	for name, x := range map[string]test{
		"http tracker, socks5": {"socks5", "http://web.example:80/announce", "tcp web.example:80", true},
		"http tracker, http":   {"http", "http://web.example:80/announce", "tcp web.example:80", false},
		"udp tracker":          {"socks5", "udp://udp.example:1337/announce", "udp 10.9.9.3:1337", false},
		"no tracker":           {"socks5h", "", "udp 10.9.9.4:6881", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := fakeproxy.New(t)
			p.NoUDP = x.noUDP
			p.Routes[person] = s.Addr()
			p.Routes["web.example:80"] = tracker.Host
			p.Names["udp.example."], p.Routes["10.9.9.3:1337"] = "10.9.9.3", faketorrent.UDP(t, person)
			if x.tracker == "" {
				p.Names["router.bittorrent.com."], p.Routes["10.9.9.4:6881"] = "10.9.9.4", faketorrent.DHT(t, s.Hash, person)
			}
			g, base := swarmed(t)
			g.Proxy = p.URL(x.scheme)
			ask := torrent.Torrent{Hash: s.Hash, Index: -1}
			if x.tracker != "" {
				ask.Trackers = []string{x.tracker}
			}
			file, err := g.Torrent(t.Context(), ask, base, Options{})
			if err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(file); !bytes.Equal(got, video) {
				t.Errorf("%d bytes", len(got))
			}
			for _, what := range []string{x.seen, "tcp " + person} {
				if !p.Seen(what) {
					t.Errorf("%s didn't go through the proxy", what)
				}
			}
			sw, err := g.join(t.Context(), ask)
			if err != nil {
				t.Fatal(err)
			}
			defer sw.Client.Close()
			if at := sw.ListenAddrs(); len(at) != 1 || at[0].String() != ":1" {
				t.Errorf("listening on %v", at)
			}
		})
	}
}

func TestTorrentProxyWithoutUDP(t *testing.T) {
	p := fakeproxy.New(t)
	p.NoUDP = true
	g, _ := swarmed(t)
	g.Proxy, g.Meet = p.URL("socks5"), 100*time.Millisecond
	for _, tracker := range []string{"udp://udp.example:1337/announce", "http://web.example/announce"} {
		_, err := g.Look(t.Context(), torrent.Torrent{Hash: "0123456789012345678901234567890123456789", Trackers: []string{tracker}, Index: -1})
		if !errors.Is(err, ErrNobody) || err.Error() != "nobody is sharing it that your proxy can find, it doesn't do UDP" {
			t.Errorf("%s: %v", tracker, err)
		}
	}
	// A proxy that's off is worth trying again
	g.Proxy = &url.URL{Scheme: "socks5", Host: "127.0.0.1:9"}
	if _, err := g.Look(t.Context(), torrent.Torrent{Hash: "0123456789012345678901234567890123456789", Index: -1}); !netx.Offline(err) {
		t.Error(err)
	}
}
