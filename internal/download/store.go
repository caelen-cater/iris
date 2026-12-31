package download

import (
	"context"
	"io"
	"os"
	"sync"

	"github.com/anacrolix/torrent/metainfo"
	"github.com/anacrolix/torrent/storage"
)

// Write one file of a torrent and nothing else
type store struct {
	f *os.File
	// Where the file sits in the torrent
	from, size int64
	// How much was already there and checked
	have   int64
	broken func(error)

	mu    sync.Mutex
	whole map[int]bool
	// Pieces shared with the files around it, kept in memory
	edges map[int][]byte
}

func (s *store) OpenTorrent(context.Context, *metainfo.Info, metainfo.Hash) (storage.TorrentImpl, error) {
	s.whole, s.edges = map[int]bool{}, map[int][]byte{}
	return storage.TorrentImpl{Piece: s.piece, Close: func() error { return nil }}, nil
}

func (s *store) piece(p metainfo.Piece) storage.PieceImpl {
	x := piece{s: s, i: p.Index(), at: p.Offset() - s.from, n: p.Length()}
	x.edge = x.at < 0 || x.at+x.n > s.size
	return x
}

type piece struct {
	s *store
	i int
	// Where it starts in the file, below 0 if it starts before it
	at, n int64
	edge  bool
}

func (p piece) ReadAt(b []byte, off int64) (int, error) {
	if !p.edge {
		return p.s.f.ReadAt(b, p.at+off)
	}
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	all := p.s.edges[p.i]
	if off >= int64(len(all)) {
		return 0, io.EOF
	}
	n := copy(b, all[off:])
	if n < len(b) {
		return n, io.EOF
	}
	return n, nil
}

func (p piece) WriteAt(b []byte, off int64) (int, error) {
	if p.edge {
		p.s.mu.Lock()
		if p.s.edges[p.i] == nil {
			p.s.edges[p.i] = make([]byte, p.n)
		}
		copy(p.s.edges[p.i][off:], b)
		p.s.mu.Unlock()
	}
	// Leave out what belongs to the files around it
	to := p.at + off
	from, end := max(0, -to), min(int64(len(b)), p.s.size-to)
	if from < end {
		if _, err := p.s.f.WriteAt(b[from:end], to+from); err != nil {
			p.s.broken(err)
			return 0, err
		}
	}
	return len(b), nil
}

func (p piece) mark(whole bool) error {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	p.s.whole[p.i] = whole
	return nil
}

func (p piece) MarkComplete() error    { return p.mark(true) }
func (p piece) MarkNotComplete() error { return p.mark(false) }

func (p piece) Completion() storage.Completion {
	p.s.mu.Lock()
	defer p.s.mu.Unlock()
	whole, known := p.s.whole[p.i]
	if !known {
		whole = !p.edge && p.at+p.n <= p.s.have
	}
	return storage.Completion{Ok: true, Complete: whole}
}
