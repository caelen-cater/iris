package netx

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"
)

var ErrNoUDP = errors.New("your proxy doesn't do UDP")

// Any public one works, it's only asked through the proxy
const dns = "1.1.1.1:53"

// Tunnel connects through a proxy for things that aren't HTTP
type Tunnel struct{ URL *url.URL }

func (t Tunnel) socks() bool { return t.URL.Scheme == "socks5" || t.URL.Scheme == "socks5h" }

func (t Tunnel) DialerNetwork() string { return "tcp" }

func (t Tunnel) Dial(ctx context.Context, addr string) (net.Conn, error) {
	if t.socks() {
		c, _, err := t.ask(ctx, connect, addr)
		return c, err
	}
	return t.http(ctx, addr)
}

// Connect to the proxy itself, giving up when the context ends
func (t Tunnel) open(ctx context.Context) (c net.Conn, done func() bool, err error) {
	port := map[string]string{"http": "80", "https": "443"}[t.URL.Scheme]
	c, err = new(net.Dialer).DialContext(ctx, "tcp", net.JoinHostPort(t.URL.Hostname(), cmp.Or(t.URL.Port(), port, "1080")))
	if err != nil {
		return nil, nil, fmt.Errorf("can't reach your proxy: %w", err)
	}
	if t.URL.Scheme == "https" {
		c = tls.Client(c, &tls.Config{ServerName: t.URL.Hostname()})
	}
	return c, context.AfterFunc(ctx, func() { c.SetDeadline(time.Unix(1, 0)) }), nil
}

func (t Tunnel) http(ctx context.Context, addr string) (net.Conn, error) {
	c, done, err := t.open(ctx)
	if err != nil {
		return nil, err
	}
	req := &http.Request{Method: "CONNECT", URL: &url.URL{Opaque: addr}, Host: addr, Header: http.Header{"User-Agent": {UserAgent()}}}
	if u := t.URL.User; u != nil {
		pass, _ := u.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(u.Username()+":"+pass)))
	}
	in := bufio.NewReader(c)
	err = req.Write(c)
	if err == nil {
		var res *http.Response
		if res, err = http.ReadResponse(in, req); err == nil && res.StatusCode != http.StatusOK {
			err = fmt.Errorf("your proxy returned %s", res.Status)
		}
	}
	if !done() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return early{c, in}, nil
}

// Keep what arrived along with the proxy's answer
type early struct {
	net.Conn
	in *bufio.Reader
}

func (e early) Read(p []byte) (int, error) { return e.in.Read(p) }

// SOCKS5 commands
const (
	connect   = 1
	associate = 3
)

// Log in and ask for something, giving back the address it answers with
func (t Tunnel) ask(ctx context.Context, command byte, addr string) (net.Conn, *net.UDPAddr, error) {
	to, err := pack(addr)
	if err != nil {
		return nil, nil, err
	}
	c, done, err := t.open(ctx)
	if err != nil {
		return nil, nil, err
	}
	at, err := t.greet(c, append([]byte{5, command, 0}, to...))
	if !done() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	return c, at, nil
}

func (t Tunnel) greet(c net.Conn, request []byte) (*net.UDPAddr, error) {
	user, pass := "", ""
	hello := []byte{5, 1, 0}
	if t.URL.User != nil {
		user = t.URL.User.Username()
		pass, _ = t.URL.User.Password()
		hello = []byte{5, 2, 0, 2}
	}
	if len(user) > 255 || len(pass) > 255 {
		return nil, errors.New("your proxy's login is too long")
	}
	var b [4]byte
	send := func(p []byte) error {
		if _, err := c.Write(p); err != nil {
			return err
		}
		_, err := io.ReadFull(c, b[:2])
		return err
	}
	if err := send(hello); err != nil {
		return nil, err
	}
	switch {
	case b[0] != 5:
		return nil, errors.New("your proxy isn't a socks5 one")
	case b[1] == 2 && t.URL.User != nil:
		login := slices.Concat([]byte{1, byte(len(user))}, []byte(user), []byte{byte(len(pass))}, []byte(pass))
		if err := send(login); err != nil {
			return nil, err
		}
		if b[1] != 0 {
			return nil, errors.New("your proxy rejected its username or password")
		}
	case b[1] != 0:
		return nil, errors.New("your proxy needs a username and password")
	}
	if _, err := c.Write(request); err != nil {
		return nil, err
	}
	if _, err := io.ReadFull(c, b[:3]); err != nil {
		return nil, err
	}
	switch b[1] {
	case 0:
		return unpack(c)
	case 2:
		if request[1] == associate {
			return nil, ErrNoUDP
		}
		return nil, errors.New("your proxy doesn't allow that connection")
	case 7:
		return nil, ErrNoUDP
	}
	return nil, fmt.Errorf("your proxy couldn't connect (%d)", b[1])
}

// Addresses look the same in requests and around each packet
func pack(addr string) ([]byte, error) {
	host, p, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(p, 10, 16)
	if err != nil {
		return nil, err
	}
	var b []byte
	ip := net.ParseIP(host)
	switch {
	case ip.To4() != nil:
		b = append([]byte{1}, ip.To4()...)
	case ip != nil:
		b = append([]byte{4}, ip...)
	case len(host) > 255:
		return nil, errors.New("host name is too long")
	default:
		b = append([]byte{3, byte(len(host))}, host...)
	}
	return binary.BigEndian.AppendUint16(b, uint16(port)), nil
}

func unpack(r io.Reader) (*net.UDPAddr, error) {
	var b [256]byte
	if _, err := io.ReadFull(r, b[:1]); err != nil {
		return nil, err
	}
	size, named := 0, false
	switch b[0] {
	case 1:
		size = net.IPv4len
	case 4:
		size = net.IPv6len
	case 3:
		if _, err := io.ReadFull(r, b[:1]); err != nil {
			return nil, err
		}
		size, named = int(b[0]), true
	default:
		return nil, errors.New("your proxy sent an address that makes no sense")
	}
	if _, err := io.ReadFull(r, b[:size]); err != nil {
		return nil, err
	}
	a := &net.UDPAddr{}
	if !named {
		a.IP = slices.Clone(b[:size])
	}
	if _, err := io.ReadFull(r, b[:2]); err != nil {
		return nil, err
	}
	a.Port = int(binary.BigEndian.Uint16(b[:2]))
	return a, nil
}

// Listen sends and receives UDP through the proxy, only socks5 has this
func (t Tunnel) Listen(ctx context.Context) (net.PacketConn, error) {
	if !t.socks() {
		return nil, ErrNoUDP
	}
	hold, at, err := t.ask(ctx, associate, "0.0.0.0:0")
	if err != nil {
		return nil, err
	}
	// Empty means the same address as the proxy
	if at.IP == nil || at.IP.IsUnspecified() {
		at.IP = hold.RemoteAddr().(*net.TCPAddr).IP
	}
	pc, err := net.ListenUDP("udp", nil)
	if err != nil {
		hold.Close()
		return nil, err
	}
	// It's over once the proxy hangs up
	go func() {
		io.Copy(io.Discard, hold)
		pc.Close()
	}()
	return &relay{pc, hold, at}, nil
}

type relay struct {
	*net.UDPConn
	hold net.Conn
	at   *net.UDPAddr
}

func (r *relay) Close() error {
	r.hold.Close()
	return r.UDPConn.Close()
}

func (r *relay) WriteTo(p []byte, to net.Addr) (int, error) {
	head, err := pack(to.String())
	if err != nil {
		return 0, err
	}
	if _, err := r.UDPConn.WriteToUDP(slices.Concat([]byte{0, 0, 0}, head, p), r.at); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (r *relay) ReadFrom(p []byte) (int, net.Addr, error) {
	b := make([]byte, 64<<10)
	for {
		n, from, err := r.UDPConn.ReadFromUDP(b)
		if err != nil {
			return 0, nil, err
		}
		// Ignore anyone else, and packets that were split up
		if !from.IP.Equal(r.at.IP) || from.Port != r.at.Port || n < 4 || b[2] != 0 {
			continue
		}
		in := bytes.NewReader(b[3:n])
		addr, err := unpack(in)
		if err != nil || addr.IP == nil {
			continue
		}
		n, _ = in.Read(p)
		return n, addr, nil
	}
}

// Steady opens again if the proxy hangs up, and only stops when it's closed
func (t Tunnel) Steady() net.PacketConn {
	s := &steady{t: t}
	s.ctx, s.stop = context.WithCancel(context.Background())
	return s
}

type steady struct {
	t    Tunnel
	ctx  context.Context
	stop context.CancelFunc
	mu   sync.Mutex
	pc   net.PacketConn
}

func (s *steady) get() (net.PacketConn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pc == nil {
		ctx, cancel := context.WithTimeout(s.ctx, 20*time.Second)
		defer cancel()
		pc, err := s.t.Listen(ctx)
		if err != nil {
			return nil, err
		}
		s.pc = pc
	}
	return s.pc, nil
}

func (s *steady) lost(pc net.PacketConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pc == pc {
		s.pc = nil
	}
	pc.Close()
}

func (s *steady) ReadFrom(p []byte) (int, net.Addr, error) {
	for s.ctx.Err() == nil {
		pc, err := s.get()
		if err == nil {
			n, from, err := pc.ReadFrom(p)
			if err == nil {
				return n, from, nil
			}
			s.lost(pc)
		}
		Sleep(s.ctx, time.Second)
	}
	return 0, nil, net.ErrClosed
}

func (s *steady) WriteTo(p []byte, to net.Addr) (int, error) {
	pc, err := s.get()
	if err != nil {
		return 0, err
	}
	return pc.WriteTo(p, to)
}

func (s *steady) Close() error {
	s.stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pc != nil {
		s.pc.Close()
	}
	return nil
}

func (s *steady) LocalAddr() net.Addr              { return &net.UDPAddr{IP: net.IPv4zero} }
func (s *steady) SetDeadline(time.Time) error      { return errors.ErrUnsupported }
func (s *steady) SetReadDeadline(time.Time) error  { return errors.ErrUnsupported }
func (s *steady) SetWriteDeadline(time.Time) error { return errors.ErrUnsupported }

// Lookup finds an address without asking this computer's network
func (t Tunnel) Lookup(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	return t.lookup(ctx, host, func(ctx context.Context) (net.Conn, error) { return t.Dial(ctx, dns) })
}

func (t Tunnel) lookup(ctx context.Context, host string, dial func(context.Context) (net.Conn, error)) ([]net.IP, error) {
	r := net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) { return dial(ctx) }}
	// The dot stops it from trying names on this network
	return r.LookupIP(ctx, "ip4", host+".")
}

// UDP checks that packets really make it there and back
func (t Tunnel) UDP(ctx context.Context) error {
	pc, err := t.Listen(ctx)
	if err != nil {
		return err
	}
	defer pc.Close()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err = t.lookup(ctx, "one.one.one.one", func(context.Context) (net.Conn, error) { return toDNS{pc.(*relay)}, nil }); err != nil {
		return ErrNoUDP
	}
	return nil
}

type toDNS struct{ *relay }

func (d toDNS) Write(p []byte) (int, error) { return d.WriteTo(p, where(dns)) }

func (d toDNS) Read(p []byte) (int, error) {
	n, _, err := d.ReadFrom(p)
	return n, err
}

// Closed by whoever opened it, this is used more than once
func (d toDNS) Close() error { return nil }

type where string

func (where) Network() string  { return "udp" }
func (w where) String() string { return string(w) }
