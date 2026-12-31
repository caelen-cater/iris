// Package faketorrent shares a torrent on this computer for tests
package faketorrent

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	alog "github.com/anacrolix/log"
	bt "github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

type Server struct {
	Hash    string
	Tracker string
	mu      sync.Mutex
	agents  map[string]bool
	client  *bt.Client
}

// Agents lists who asked the tracker
func (s *Server) Agents() (out []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for a := range s.agents {
		out = append(out, a)
	}
	return out
}

// Sent is how many bytes of files were uploaded
func (s *Server) Sent() int64 { st := s.client.Stats(); return st.BytesWrittenData.Int64() }

func (s *Server) Stop() { s.client.Close() }

// Local keeps a client on this computer
func Local(c *bt.ClientConfig) {
	c.NoDHT, c.DisableIPv6, c.DisablePEX = true, true, true
	c.ListenHost = func(string) string { return "127.0.0.1" }
}

// New shares these files, named by path
func New(t *testing.T, files map[string][]byte) *Server {
	dir := t.TempDir()
	root := filepath.Join(dir, "Shared")
	for name, b := range files {
		p := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	info := metainfo.Info{PieceLength: 256 << 10}
	if err := info.BuildFromFilePath(root); err != nil {
		t.Fatal(err)
	}
	var m metainfo.MetaInfo
	var err error
	if m.InfoBytes, err = bencode.Marshal(info); err != nil {
		t.Fatal(err)
	}

	s := &Server{Hash: m.HashInfoBytes().HexString(), agents: map[string]bool{}}
	c := bt.NewDefaultClientConfig()
	Local(c)
	c.Seed, c.DataDir, c.ListenPort = true, dir, 0
	c.Logger, c.Slogger = alog.NewLogger("x").WithFilterLevel(alog.Disabled), slog.New(slog.NewTextHandler(io.Discard, nil))
	if s.client, err = bt.NewClient(c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.client.Close() })
	tor, err := s.client.AddTorrent(&m)
	if err != nil {
		t.Fatal(err)
	}
	if err := tor.VerifyDataContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.agents[r.UserAgent()] = true
		s.mu.Unlock()
		p := s.client.LocalPort()
		fmt.Fprintf(w, "d8:intervali60e5:peers6:%se", []byte{127, 0, 0, 1, byte(p >> 8), byte(p)})
	}))
	t.Cleanup(h.Close)
	s.Tracker = h.URL + "/announce"
	return s
}
