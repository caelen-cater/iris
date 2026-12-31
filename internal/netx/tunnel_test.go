package netx

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/netx/fakeproxy"
)

func TestTunnel(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			// Speak first to check nothing gets lost
			io.WriteString(c, "hello")
			c.Close()
		}
	}()
	p := fakeproxy.New(t)
	p.Routes["10.9.9.9:80"], p.Routes["far.example:80"] = l.Addr().String(), l.Addr().String()
	p.Names["far.example."] = "10.9.9.9"
	p.Names["one.one.one.one."] = "1.1.1.1"
	for _, scheme := range []string{"socks5", "socks5h", "http"} {
		tun := Tunnel{p.URL(scheme)}
		for _, addr := range []string{"10.9.9.9:80", "far.example:80"} {
			c, err := tun.Dial(t.Context(), addr)
			if err != nil {
				t.Fatalf("%s %s: %v", scheme, addr, err)
			}
			if b, _ := io.ReadAll(c); string(b) != "hello" {
				t.Errorf("%s got %q", scheme, b)
			}
			c.Close()
		}
		if _, err := tun.Dial(t.Context(), "10.1.1.1:80"); err == nil {
			t.Errorf("%s: connected to nothing", scheme)
		}
		if ips, err := tun.Lookup(t.Context(), "far.example"); err != nil || len(ips) != 1 || ips[0].String() != "10.9.9.9" {
			t.Errorf("%s: %v %v", scheme, ips, err)
		}
		if err := tun.UDP(t.Context()); (err == nil) != strings.HasPrefix(scheme, "socks") {
			t.Errorf("%s: %v", scheme, err)
		}
		bad := p.URL(scheme)
		bad.User = url.UserPassword("me", "wrong")
		if _, err := (Tunnel{bad}).Dial(t.Context(), "10.9.9.9:80"); err == nil {
			t.Errorf("%s: wrong password worked", scheme)
		}
	}
	p.NoUDP = true
	if err := (Tunnel{p.URL("socks5")}).UDP(t.Context()); !errors.Is(err, ErrNoUDP) {
		t.Error(err)
	}
}

func TestTunnelGivesUp(t *testing.T) {
	// Takes connections and never says anything
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	for _, scheme := range []string{"socks5", "http"} {
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		start := time.Now()
		if _, err := (Tunnel{&url.URL{Scheme: scheme, Host: l.Addr().String()}}).Dial(ctx, "10.9.9.9:80"); err == nil || time.Since(start) > 5*time.Second {
			t.Errorf("%s: %v", scheme, err)
		}
		cancel()
	}
}

func TestTunnelHangsUp(t *testing.T) {
	echo, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		b := make([]byte, 99)
		for {
			n, from, err := echo.ReadFrom(b)
			if err != nil {
				return
			}
			echo.WriteTo(b[:n], from)
		}
	}()
	p := fakeproxy.New(t)
	p.Routes["10.9.9.9:7"] = echo.LocalAddr().String()
	pc := Tunnel{p.URL("socks5")}.Steady()
	got := make(chan string)
	go func() {
		defer close(got)
		b := make([]byte, 99)
		for {
			n, from, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			got <- from.String() + " " + string(b[:n])
		}
	}()
	to := &net.UDPAddr{IP: net.IPv4(10, 9, 9, 9), Port: 7}
	for _, say := range []string{"one", "two"} {
		deadline := time.After(10 * time.Second)
		for answered := false; !answered; {
			pc.WriteTo([]byte(say), to)
			select {
			case s := <-got:
				if s != "10.9.9.9:7 "+say {
					t.Errorf("got %q", s)
				}
				answered = true
			case <-time.After(100 * time.Millisecond):
			case <-deadline:
				t.Fatalf("no answer to %q", say)
			}
		}
		p.HangUp()
	}
	pc.Close()
	for stop := time.After(5 * time.Second); ; {
		select {
		case _, more := <-got:
			if !more {
				return
			}
		case <-stop:
			t.Fatal("didn't stop")
		}
	}
}
