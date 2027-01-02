package notice

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gofrs/flock"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/library"
)

// What a debrid message clip means
type Kind string

const (
	Pending Kind = "pending"
	Account Kind = "account"
	Removed Kind = "removed"
	Unknown Kind = "unknown"
)

type Note struct {
	Hash    string    `json:"hash"`
	Kind    Kind      `json:"kind"`
	Seconds int       `json:"seconds"`
	For     string    `json:"for"`
	Seen    time.Time `json:"seen"`
}

// Hashes that ship with Iris
//
//go:embed known.json
var shipped []byte

const (
	longest = 3 * time.Minute
	biggest = 200 << 20
)

// Spot a message clip sent in place of the real video
func Identify(path, from, label string, runtime time.Duration) (Note, bool, error) {
	st, err := os.Stat(path)
	if err != nil || st.Size() > biggest {
		return Note{}, false, err
	}
	hash, err := sum(path)
	if err != nil {
		return Note{}, false, err
	}
	length := library.Duration(path)
	n := Note{Hash: hash, Kind: Unknown, Seconds: int(length.Seconds()), For: label, Seen: time.Now()}

	known := map[string]Kind{}
	if err := json.Unmarshal(shipped, &known); err != nil {
		return n, false, err
	}
	mine, err := List()
	if err != nil {
		return n, false, err
	}
	for _, x := range mine {
		if x.Kind != Unknown {
			known[x.Hash] = x.Kind
		}
	}
	if k, ok := known[hash]; ok {
		n.Kind = k
		return n, true, nil
	}
	// Real short films have a matching runtime on Nomdex
	if length == 0 || length > longest || (runtime > 0 && length >= runtime/2) {
		return n, false, nil
	}
	n.Kind = guess(from)
	return n, true, edit(func(ns []Note) ([]Note, error) {
		if slices.ContainsFunc(ns, func(x Note) bool { return x.Hash == hash }) {
			return ns, nil
		}
		return append(ns, n), nil
	})
}

// Go by the clip's file name when its hash is new
func guess(name string) Kind {
	name = strings.ToLower(name)
	for _, g := range []struct {
		kind  Kind
		words []string
	}{
		{Removed, []string{"infring", "copyright", "removed", "takedown"}},
		{Account, []string{"access", "expired", "subscription", "premium", "account"}},
		{Pending, []string{"downloading", "caching", "queued"}},
		{Removed, []string{"failed", "error"}},
	} {
		for _, w := range g.words {
			if strings.Contains(name, w) {
				return g.kind
			}
		}
	}
	return Unknown
}

func sum(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func List() ([]Note, error) {
	d, err := config.StateDir()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(d, "notices.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var ns []Note
	if err == nil {
		err = json.Unmarshal(b, &ns)
	}
	return ns, err
}

// Label a clip by its hash or the start of it
func Set(prefix string, k Kind) (Note, error) {
	var got Note
	switch k {
	case Pending, Account, Removed:
	default:
		return got, fmt.Errorf("%q should be pending, account or removed", k)
	}
	err := edit(func(ns []Note) ([]Note, error) {
		at := -1
		for i, n := range ns {
			if strings.HasPrefix(n.Hash, strings.ToLower(prefix)) {
				if at >= 0 {
					return nil, errors.New("more than one clip starts with that, use more of the hash")
				}
				at = i
			}
		}
		if at < 0 || len(prefix) < 4 {
			return nil, fmt.Errorf("no clip with hash %q", prefix)
		}
		ns[at].Kind = k
		got = ns[at]
		return ns, nil
	})
	return got, err
}

func edit(fn func([]Note) ([]Note, error)) error {
	d, err := config.StateDir()
	if err != nil {
		return err
	}
	l := flock.New(filepath.Join(d, "notices.lock"))
	if err := l.Lock(); err != nil {
		return err
	}
	defer l.Unlock()
	ns, err := List()
	if err != nil {
		return err
	}
	if ns, err = fn(ns); err != nil {
		return err
	}
	b, err := json.MarshalIndent(ns, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(d, "notices.json")
	if err := os.WriteFile(p+".tmp", b, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}
