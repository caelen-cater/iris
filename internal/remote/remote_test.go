package remote

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/netx"
	"github.com/caelen-cater/iris/internal/nomdex"
)

func server(t *testing.T) (config.Mirror, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	_, priv, _ := ed25519.GenerateKey(nil)
	key, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	sc := &ssh.ServerConfig{PasswordCallback: func(_ ssh.ConnMetadata, p []byte) (*ssh.Permissions, error) {
		if string(p) != "pw" {
			return nil, errors.New("no")
		}
		return nil, nil
	}}
	sc.AddHostKey(key)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c, sc)
		}
	}()
	return config.Mirror{Host: "127.0.0.1", Port: l.Addr().(*net.TCPAddr).Port, User: "u", Password: "pw",
		Path: filepath.Join(t.TempDir(), "media")}, ssh.FingerprintSHA256(key.PublicKey())
}

func serve(c net.Conn, sc *ssh.ServerConfig) {
	_, chans, reqs, err := ssh.NewServerConn(c, sc)
	if err != nil {
		return
	}
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		ch, rs, err := nc.Accept()
		if err != nil {
			return
		}
		go func() {
			for r := range rs {
				r.Reply(r.Type == "subsystem", nil)
			}
		}()
		s, err := sftp.NewServer(ch)
		if err != nil {
			return
		}
		go func() { s.Serve(); ch.Close() }()
	}
}

func TestHostKey(t *testing.T) {
	c, fp := server(t)
	_, err := Dial(c)
	var u UnknownHost
	if !errors.As(err, &u) || u.Fingerprint != fp {
		t.Errorf("new host: %v", err)
	}
	c.HostKey = "SHA256:nope"
	if _, err := Dial(c); err == nil {
		t.Error("connected to the wrong key")
	}
	c.HostKey = fp
	conn, err := Dial(c)
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
}

func TestPutAndScan(t *testing.T) {
	c, fp := server(t)
	c.HostKey = fp
	conn, err := Dial(c)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if ix, err := conn.Scan(t.Context()); err != nil || len(ix) != 0 {
		t.Errorf("no folder yet: %v %v", ix, err)
	}
	local := filepath.Join(t.TempDir(), "x")
	os.WriteFile(local, make([]byte, 300_000), 0o644)
	rel := "Show A [1]/Season 1/Show A - S01E01 - Pilot [1].mkv"
	var last int64
	for range 2 { // Upload twice to test replacing
		if err := conn.Put(context.Background(), local, rel, func(d, _ int64) { last = d }); err != nil {
			t.Fatal(err)
		}
	}
	st, err := os.Stat(filepath.Join(c.Path, rel))
	if err != nil || st.Size() != 300_000 || last != 300_000 {
		t.Errorf("upload: %v %v, progress %d", st, err, last)
	}
	ix, err := conn.Scan(t.Context())
	if _, ok := ix.Episode(nomdex.Media{Kind: nomdex.TV, TMDB: 1}, 1, 1); err != nil || !ok || len(ix) != 1 || ix[0].Path != rel {
		t.Errorf("scan: %v %v", ix, err)
	}
}

func TestDebug(t *testing.T) {
	c, fp := server(t)
	c.HostKey = fp
	var got []string
	netx.Debug(func(s string) { got = append(got, s) })
	defer netx.Debug(nil)
	conn, err := Dial(c)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	local := filepath.Join(t.TempDir(), "x")
	os.WriteFile(local, []byte("12345"), 0o644)
	if err := conn.Put(context.Background(), local, "x.mkv", nil); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(got, "\n")
	if len(got) != 4 || !strings.Contains(all, "5 bytes") || strings.Contains(all, c.Password) {
		t.Errorf("got %d lines:\n%s", len(got), all)
	}
}
