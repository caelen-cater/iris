// Package fakeproxy is a proxy on this computer for tests, with a made up internet behind it
package fakeproxy

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

type Proxy struct {
	// Made up addresses and where they really are
	Routes map[string]string
	// Names its DNS server knows
	Names map[string]string
	// Turn down UDP like many proxies do
	NoUDP bool

	addr string
	mu   sync.Mutex
	seen map[string]bool
	udp  []net.Conn
}

func New(t *testing.T) *Proxy {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	p := &Proxy{Routes: map[string]string{}, Names: map[string]string{}, addr: l.Addr().String(), seen: map[string]bool{}}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				in := bufio.NewReader(c)
				if b, err := in.Peek(1); err == nil && b[0] == 5 {
					p.socks(c, in)
				} else if err == nil {
					p.http(c, in)
				}
			}()
		}
	}()
	return p
}

// URL has the login me and pw
func (p *Proxy) URL(scheme string) *url.URL {
	return &url.URL{Scheme: scheme, Host: p.addr, User: url.UserPassword("me", "pw")}
}

// Seen is if anything asked for this, like "tcp 10.0.0.1:80" or "dns name."
func (p *Proxy) Seen(what string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.seen[what]
}

// HangUp ends everyone's UDP
func (p *Proxy) HangUp() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, c := range p.udp {
		c.Close()
	}
	p.udp = nil
}

func (p *Proxy) route(kind, addr string) (string, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seen[kind+" "+addr] = true
	to, ok := p.Routes[addr]
	return to, ok
}

func (p *Proxy) join(c net.Conn, in io.Reader, addr, ok, no string) {
	if addr == "1.1.1.1:53" {
		p.route("tcp", addr)
		io.WriteString(c, ok)
		p.dns(c, in)
		return
	}
	to, found := p.route("tcp", addr)
	out, err := net.Dial("tcp", to)
	if !found || err != nil {
		io.WriteString(c, no)
		return
	}
	defer out.Close()
	io.WriteString(c, ok)
	go func() { io.Copy(out, in); out.Close() }()
	io.Copy(c, out)
}

func (p *Proxy) http(c net.Conn, in *bufio.Reader) {
	req, err := http.ReadRequest(in)
	if err != nil {
		return
	}
	login := http.Request{Header: http.Header{"Authorization": req.Header["Proxy-Authorization"]}}
	if user, pass, _ := login.BasicAuth(); user != "me" || pass != "pw" {
		io.WriteString(c, "HTTP/1.1 407 Proxy Authentication Required\r\n\r\n")
		return
	}
	if req.Method != "CONNECT" {
		addr := req.Host
		if req.URL.Port() == "" {
			addr += ":80"
		}
		to, ok := p.route("tcp", addr)
		out, err := net.Dial("tcp", to)
		if !ok || err != nil {
			io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\n\r\n")
			return
		}
		defer out.Close()
		req.Close = true
		req.Write(out)
		io.Copy(c, out)
		return
	}
	p.join(c, in, req.Host, "HTTP/1.1 200 OK\r\n\r\n", "HTTP/1.1 502 Bad Gateway\r\n\r\n")
}

func (p *Proxy) socks(c net.Conn, in *bufio.Reader) {
	b := make([]byte, 600)
	io.ReadFull(in, b[:2])
	io.ReadFull(in, b[:b[1]])
	c.Write([]byte{5, 2})
	io.ReadFull(in, b[:2])
	user := make([]byte, b[1])
	io.ReadFull(in, user)
	io.ReadFull(in, b[:1])
	pass := make([]byte, b[0])
	io.ReadFull(in, pass)
	if string(user) != "me" || string(pass) != "pw" {
		c.Write([]byte{1, 1})
		return
	}
	c.Write([]byte{1, 0})
	io.ReadFull(in, b[:3])
	command, addr := b[1], read(in)
	const empty = "\x01\x00\x00\x00\x00\x00\x00"
	switch {
	case command == 1:
		p.join(c, in, addr, "\x05\x00\x00"+empty, "\x05\x05\x00"+empty)
	case p.NoUDP:
		io.WriteString(c, "\x05\x07\x00"+empty)
	default:
		pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
		if err != nil {
			return
		}
		defer pc.Close()
		p.mu.Lock()
		p.udp = append(p.udp, c)
		p.mu.Unlock()
		go p.relay(pc)
		io.WriteString(c, "\x05\x00\x00\x01\x00\x00\x00\x00"+string(binary.BigEndian.AppendUint16(nil, uint16(pc.LocalAddr().(*net.UDPAddr).Port))))
		io.Copy(io.Discard, in)
	}
}

func read(r io.Reader) string {
	b := make([]byte, 256)
	io.ReadFull(r, b[:1])
	host := ""
	switch b[0] {
	case 1:
		io.ReadFull(r, b[:4])
		host = net.IP(b[:4]).String()
	case 4:
		io.ReadFull(r, b[:16])
		host = net.IP(b[:16]).String()
	case 3:
		io.ReadFull(r, b[:1])
		n := b[0]
		io.ReadFull(r, b[:n])
		host = string(b[:n])
	}
	io.ReadFull(r, b[:2])
	return net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(b))))
}

// Pass packets on, answering with the made up address they were sent to
func (p *Proxy) relay(pc net.PacketConn) {
	out, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		return
	}
	defer out.Close()
	var mu sync.Mutex
	var client net.Addr
	back := map[string]string{}
	answer := func(from string, data []byte) {
		a, err := net.ResolveUDPAddr("udp4", from)
		if err != nil {
			return
		}
		head := binary.BigEndian.AppendUint16(append([]byte{0, 0, 0, 1}, a.IP.To4()...), uint16(a.Port))
		mu.Lock()
		defer mu.Unlock()
		pc.WriteTo(append(head, data...), client)
	}
	go func() {
		b := make([]byte, 64<<10)
		for {
			n, from, err := out.ReadFrom(b)
			if err != nil {
				return
			}
			mu.Lock()
			name := back[from.String()]
			mu.Unlock()
			if name != "" {
				answer(name, b[:n])
			}
		}
	}()
	b := make([]byte, 64<<10)
	for {
		n, from, err := pc.ReadFrom(b)
		if err != nil {
			return
		}
		mu.Lock()
		client = from
		mu.Unlock()
		in := &rest{b[3:n]}
		addr := read(in)
		to, found := p.route("udp", addr)
		if addr == "1.1.1.1:53" {
			answer(addr, p.answer(in.b))
			continue
		}
		if a, err := net.ResolveUDPAddr("udp4", to); found && err == nil {
			mu.Lock()
			back[a.String()] = addr
			mu.Unlock()
			out.WriteTo(in.b, a)
		}
	}
}

type rest struct{ b []byte }

func (r *rest) Read(p []byte) (int, error) {
	n := copy(p, r.b)
	r.b = r.b[n:]
	return n, nil
}

func (p *Proxy) dns(c net.Conn, in io.Reader) {
	for {
		size := make([]byte, 2)
		if _, err := io.ReadFull(in, size); err != nil {
			return
		}
		q := make([]byte, binary.BigEndian.Uint16(size))
		io.ReadFull(in, q)
		a := p.answer(q)
		c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(a))), a...))
	}
}

func (p *Proxy) answer(q []byte) []byte {
	var m dnsmessage.Message
	if err := m.Unpack(q); err != nil || len(m.Questions) != 1 {
		return nil
	}
	m.Response, m.RecursionAvailable, m.Additionals = true, true, nil
	name := m.Questions[0].Name
	p.mu.Lock()
	ip := net.ParseIP(p.Names[name.String()]).To4()
	p.seen["dns "+name.String()] = true
	p.mu.Unlock()
	if ip == nil {
		m.RCode = dnsmessage.RCodeNameError
	} else if m.Questions[0].Type == dnsmessage.TypeA {
		m.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: name, Class: dnsmessage.ClassINET, TTL: 60}, Body: &dnsmessage.AResource{A: [4]byte(ip)}}}
	}
	b, err := m.Pack()
	if err != nil {
		panic(fmt.Sprint("dns answer: ", err))
	}
	return b
}
