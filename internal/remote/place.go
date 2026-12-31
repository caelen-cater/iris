package remote

import (
	"context"
	"path"
	"path/filepath"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/library"
)

// Place is a connection to a mirror
type Place interface {
	Put(ctx context.Context, local, rel string, p func(done, total int64)) error
	Scan(ctx context.Context) (library.Index, error)
	Test(ctx context.Context) error
	Alive() bool
	Close()
}

func Open(m config.Mirror) (Place, error) {
	c, err := Dial(m)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Address shows where a file ends up
func Address(m config.Mirror, rel string) string {
	return m.Host + ":" + path.Join(m.Path, filepath.ToSlash(rel))
}
