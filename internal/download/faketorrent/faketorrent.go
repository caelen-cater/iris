// Package faketorrent shares a torrent on this computer for tests
package faketorrent

import (
	"cmp"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/dht/v2/krpc"
	peer_store "github.com/anacrolix/dht/v2/peer-store"
	alog "github.com/anacrolix/log"
	bt "github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
)

type Server struct {
	Hash    string
	Tracker string
	// What the tracker tells people to connect to, when it isn't Addr
	Claim  string
	mu     sync.Mutex
	agents map[string]bool
	client *bt.Client
}

// Addr is where it's being shared from
func (s *Server) Addr() string { return fmt.Sprint("127.0.0.1:", s.client.LocalPort()) }

func compact(addr string) []byte {
	a := netip.MustParseAddrPort(addr)
	b, _ := a.MarshalBinary()
	// Ports go the other way round
	return append(b[:4], b[5], b[4])
}

// UDP answers like a tracker, telling everyone to connect to this address
func UDP(t *testing.T, claim string) (addr string) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		b := make([]byte, 2048)
		for {
			n, from, err := pc.ReadFrom(b)
			if err != nil {
				return
			}
			if n < 16 {
				continue
			}
			action, id := b[8:12], b[12:16]
			switch action[3] {
			case 0:
				pc.WriteTo(slices.Concat(action, id, []byte("12345678")), from)
			case 1:
				pc.WriteTo(slices.Concat(action, id, []byte{0, 0, 0, 60, 0, 0, 0, 0, 0, 0, 0, 1}, compact(claim)), from)
			}
		}
	}()
	return pc.LocalAddr().String()
}

// DHT is a node that only knows who has this torrent
func DHT(t *testing.T, hash, claim string) (addr string) {
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := dht.NewDefaultServerConfig()
	c.Conn, c.NoSecurity, c.Logger = pc, true, alog.NewLogger("x").WithFilterLevel(alog.Disabled)
	c.StartingNodes = func() ([]dht.Addr, error) { return nil, nil }
	c.PeerStore = knows{peer_store.InfoHash(metainfo.NewHashFromHex(hash)), claim}
	s, err := dht.NewServer(c)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return pc.LocalAddr().String()
}

type knows struct {
	hash  peer_store.InfoHash
	claim string
}

func (k knows) AddPeer(peer_store.InfoHash, krpc.NodeAddr) {}

func (k knows) GetPeers(h peer_store.InfoHash) []krpc.NodeAddr {
	if h != k.hash {
		return nil
	}
	a := netip.MustParseAddrPort(k.claim)
	return []krpc.NodeAddr{{IP: a.Addr().AsSlice(), Port: int(a.Port())}}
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
		fmt.Fprintf(w, "d8:intervali60e5:peers6:%se", compact(cmp.Or(s.Claim, s.Addr())))
	}))
	t.Cleanup(h.Close)
	s.Tracker = h.URL + "/announce"
	return s
}
