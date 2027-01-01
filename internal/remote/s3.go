package remote

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/library"
	"github.com/caelen-cater/iris/internal/netx"
)

const (
	aws = "s3.amazonaws.com"
	// Parts sent at once for each file, all kept in memory
	threads = 3
	// S3 allows 10,000 parts, so bigger files need bigger ones
	partSize, maxParts = 16 << 20, 9000
)

type bucket struct {
	s3   *minio.Client
	name string
	dir  string
}

// Replace the name the library sends
type named struct{ http.RoundTripper }

func (n named) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("User-Agent", netx.UserAgent())
	return n.RoundTripper.RoundTrip(req)
}

func openS3(c config.Mirror, proxy string, tries int) (*bucket, error) {
	if c.AccessKey == "" || c.SecretKey == "" {
		return nil, errors.New("it needs an access_key and a secret_key")
	}
	host, secure, err := config.ParseEndpoint(c.Endpoint)
	if err != nil {
		return nil, err
	}
	if host == "" {
		host = aws
	}
	h, err := netx.Uploader(proxy)
	if err != nil {
		return nil, err
	}
	cl, err := minio.New(host, &minio.Options{
		Creds:      credentials.NewStaticV4(c.AccessKey, c.SecretKey, ""),
		Secure:     secure,
		Region:     region(c.Region, host),
		Transport:  named{h.Transport},
		MaxRetries: tries,
	})
	if err != nil {
		return nil, err
	}
	return &bucket{s3: cl, name: c.Bucket, dir: strings.Trim(c.Path, "/")}, nil
}

var regional = regexp.MustCompile(`^s3\.([a-z0-9-]+)\.(backblazeb2|wasabisys)\.com$`)

// Empty means ask the service, which not every key is allowed to do
func region(set, host string) string {
	if set != "" {
		return set
	}
	if m := regional.FindStringSubmatch(host); m != nil {
		return m[1]
	}
	if strings.HasSuffix(host, ".r2.cloudflarestorage.com") {
		return "auto"
	}
	return ""
}

func (b *bucket) Close() {}

// Every request makes its own connection if it needs one
func (b *bucket) Alive() bool { return true }

func (b *bucket) key(rel string) string { return path.Join(b.dir, filepath.ToSlash(rel)) }

// The file only shows up once every part has arrived
func (b *bucket) Put(ctx context.Context, local, rel string, p func(done, total int64)) error {
	return b.wrap(ctx, b.put(ctx, local, b.key(rel), p))
}

func (b *bucket) put(ctx context.Context, local, key string, p func(done, total int64)) error {
	in, err := os.Open(local)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	netx.Debugf("S3 sending %s, %d bytes, to %s", local, st.Size(), key)
	// Clear parts left by an upload that was cut off, they cost money
	if err := b.s3.RemoveIncompleteUpload(ctx, b.name, key); err != nil {
		netx.Debugf("S3 couldn't clear old parts: %v", netx.Scrub(err))
	}
	_, err = b.s3.PutObject(ctx, b.name, key, in, st.Size(), minio.PutObjectOptions{
		ContentType:           contentType(local),
		Progress:              &meter{total: st.Size(), p: p},
		PartSize:              uint64(max(partSize, st.Size()/maxParts)),
		NumThreads:            threads,
		ConcurrentStreamParts: true,
		// Every service checks this one
		SendContentMd5: true,
	})
	if err != nil {
		return err
	}
	got, err := b.s3.StatObject(ctx, b.name, key, minio.StatObjectOptions{})
	if err == nil && got.Size != st.Size() {
		err = fmt.Errorf("uploaded %d of %d bytes", got.Size, st.Size())
	}
	return err
}

func contentType(file string) string {
	switch strings.ToLower(filepath.Ext(file)) {
	case ".mkv":
		return "video/x-matroska"
	case ".mp4":
		return "video/mp4"
	}
	return "application/octet-stream"
}

// Count bytes as the library reads them
type meter struct {
	done, total int64
	p           func(done, total int64)
}

func (m *meter) Read(b []byte) (int, error) {
	m.done = min(m.done+int64(len(b)), m.total)
	if m.p != nil && len(b) > 0 {
		m.p(m.done, m.total)
	}
	return len(b), nil
}

func (b *bucket) Scan(ctx context.Context) (library.Index, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	var ix library.Index
	for o := range b.s3.ListObjects(ctx, b.name, minio.ListObjectsOptions{Prefix: b.prefix(), Recursive: true}) {
		if o.Err != nil {
			return nil, b.wrap(ctx, o.Err)
		}
		if e, ok := library.ParseName(strings.TrimPrefix(o.Key, b.prefix())); ok {
			ix = append(ix, e)
		}
	}
	return ix, ctx.Err()
}

func (b *bucket) prefix() string {
	if b.dir == "" {
		return ""
	}
	return b.dir + "/"
}

// Start an upload and cancel it, so nothing is left behind
func (b *bucket) Test(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	for o := range b.s3.ListObjects(ctx, b.name, minio.ListObjectsOptions{Prefix: b.prefix(), MaxKeys: 1}) {
		if o.Err != nil {
			return b.wrap(ctx, o.Err)
		}
		break
	}
	core, key := minio.Core{Client: b.s3}, b.key(".iris-test")
	id, err := core.NewMultipartUpload(ctx, b.name, key, minio.PutObjectOptions{})
	if err == nil {
		err = core.AbortMultipartUpload(ctx, b.name, key, id)
	}
	return b.wrap(ctx, err)
}

func (b *bucket) wrap(ctx context.Context, err error) error {
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	}
	switch minio.ToErrorResponse(err).Code {
	case "NoSuchBucket":
		return fmt.Errorf("there's no bucket called %s", b.name)
	case "InvalidAccessKeyId":
		return errors.New("the access key was rejected")
	case "SignatureDoesNotMatch":
		return errors.New("the secret key was rejected")
	case "AccessDenied":
		return fmt.Errorf("the key isn't allowed to do that in %s, it needs to read and write", b.name)
	}
	return netx.Scrub(err)
}
