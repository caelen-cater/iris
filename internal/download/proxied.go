package download

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/anacrolix/dht/v2"
	bt "github.com/anacrolix/torrent"

	"github.com/caelen-cater/iris/internal/netx"
)

var errFewer = fmt.Errorf("%w that your proxy can find, it doesn't do UDP", ErrNobody)

// Proxied keeps everything a torrent does inside a proxy
type proxied struct {
	netx.Tunnel
	udp bool
}

// Stop it from connecting, listening or looking up names from here
func through(u *url.URL, c *bt.ClientConfig) *proxied {
	p := &proxied{Tunnel: netx.Tunnel{URL: u}}
	c.DisableTCP, c.DisableUTP, c.NoDHT = true, true, true
	c.DialForPeerConns, c.AcceptPeerConnections = false, false
	c.HTTPProxy = http.ProxyURL(u)
	c.HTTPDialContext, c.TrackerDialContext = nil, nil
	c.ListenPacket = func(string, string) (net.PacketConn, error) { return nil, errors.ErrUnsupported }
	c.TrackerListenPacket = func(string, string) (net.PacketConn, error) { return p.Steady(), nil }
	c.DhtStartingNodes = func(string) dht.StartingNodesGetter {
		return func() (out []dht.Addr, err error) {
			for _, a := range p.find(context.Background(), dht.DefaultGlobalBootstrapHostPorts) {
				if u, err := net.ResolveUDPAddr("udp", a); err == nil {
					out = append(out, dht.NewAddr(u))
				}
			}
			if len(out) == 0 {
				err = errors.New("nothing to start from")
			}
			return out, err
		}
	}
	return p
}

// Start looking for people through the proxy, giving back the trackers it can use
func (p *proxied) start(ctx context.Context, cl *bt.Client, trackers []string) ([]string, error) {
	cl.AddListener(nowhere{})
	cl.AddDialer(p.Tunnel)
	try, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	pc, err := p.Listen(try)
	switch {
	case err == nil:
		pc.Close()
		p.udp = true
	case !errors.Is(err, netx.ErrNoUDP):
		return nil, err
	}
	var web, rest []string
	for _, x := range trackers {
		u, err := url.Parse(x)
		if err != nil {
			continue
		}
		switch u.Scheme {
		case "http", "https":
			web = append(web, x)
		case "udp", "udp4", "udp6":
			rest = append(rest, u.Host)
		}
	}
	if !p.udp {
		if len(web) == 0 {
			return nil, errFewer
		}
		return web, nil
	}
	for _, a := range p.find(try, rest) {
		web = append(web, "udp://"+a+"/announce")
	}
	s, err := cl.NewAnacrolixDhtServer(p.Steady())
	if err != nil {
		return nil, err
	}
	cl.AddDhtServer(bt.AnacrolixDhtServerWrapper{Server: s})
	go func() {
		<-cl.Closed()
		s.Close()
	}()
	return web, nil
}

// Look up these names through the proxy, leaving out any that don't exist
func (p *proxied) find(ctx context.Context, all []string) (out []string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	found := make([]string, len(all))
	var wg sync.WaitGroup
	for i, x := range all {
		wg.Go(func() {
			host, port, err := net.SplitHostPort(x)
			if err != nil {
				return
			}
			if ips, err := p.Lookup(ctx, host); err == nil && len(ips) > 0 {
				found[i] = net.JoinHostPort(ips[0].String(), port)
			}
		})
	}
	wg.Wait()
	for _, x := range found {
		if x != "" {
			out = append(out, x)
		}
	}
	return out
}

// Trackers turn away port 0, so give them one that nobody can connect to
type nowhere struct{}

func (nowhere) Accept() (net.Conn, error) { return nil, net.ErrClosed }
func (nowhere) Addr() net.Addr            { return &net.TCPAddr{Port: 1} }
