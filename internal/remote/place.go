package remote

import (
	"context"
	"path"
	"path/filepath"
	"strings"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/library"
)

// Place is a connection to a mirror
type Place interface {
	Put(ctx context.Context, local, rel string, p func(done, total int64)) error
	// Scan gives paths from the mirror's own folder
	Scan(ctx context.Context) (library.Index, error)
	Test(ctx context.Context) error
	Alive() bool
	Close()
}

func Open(m config.Mirror, proxy string) (Place, error) { return open(m, proxy, 0) }

// Quick doesn't retry, for checking settings
func Quick(m config.Mirror, proxy string) (Place, error) { return open(m, proxy, 1) }

func open(m config.Mirror, proxy string, tries int) (Place, error) {
	if m.Type == config.S3 {
		b, err := openS3(m, proxy, tries)
		if err != nil {
			return nil, err
		}
		return b, nil
	}
	c, err := Dial(m)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Address shows where a file ends up
func Address(m config.Mirror, rel string) string {
	rel = filepath.ToSlash(rel)
	if m.Type == config.S3 {
		return "s3://" + path.Join(m.Bucket, strings.Trim(m.Path, "/"), rel)
	}
	return m.Host + ":" + path.Join(m.Path, rel)
}
