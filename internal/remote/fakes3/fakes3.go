// Package fakes3 is a small S3 service for tests
package fakes3

import (
	"bufio"
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caelen-cater/iris/internal/config"
)

type Server struct {
	mu      sync.Mutex
	Files   map[string][]byte
	Uploads map[string]map[int][]byte
	Agents  map[string]bool
	// Runs before each part is accepted
	Part func()
	// Turns everything away
	Down bool
	Puts int
}

func New(t *testing.T) (*Server, config.Mirror) {
	s := &Server{Files: map[string][]byte{}, Uploads: map[string]map[int][]byte{}, Agents: map[string]bool{}}
	h := httptest.NewServer(s)
	t.Cleanup(h.Close)
	return s, config.Mirror{Name: "s3", Type: config.S3, Endpoint: h.URL, Bucket: "films", AccessKey: "FAKEACCESS", SecretKey: "FAKESECRET", Path: "/media/"}
}

// Look runs fn while nothing else is changing
func (s *Server) Look(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

func fail(w http.ResponseWriter, status int, code string) {
	w.WriteHeader(status)
	fmt.Fprintf(w, "<Error><Code>%s</Code><Message>no</Message></Error>", code)
}

func text(s string) string {
	var b strings.Builder
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := read(r)
	q := r.URL.Query()
	if q.Has("partNumber") && s.Part != nil {
		s.Part()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Agents[r.UserAgent()] = true
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	sum := md5.Sum(body)
	etag := fmt.Sprintf(`"%x"`, sum)
	switch {
	case s.Down:
		fail(w, 403, "AccessDenied")
	case !strings.Contains(r.Header.Get("Authorization"), "Credential=FAKEACCESS/"):
		fail(w, 403, "InvalidAccessKeyId")
	case bucket != "films":
		fail(w, 404, "NoSuchBucket")
	case err != nil:
		fail(w, 400, "IncompleteBody")
	case r.Method == "PUT" && r.Header.Get("Content-MD5") != base64.StdEncoding.EncodeToString(sum[:]):
		fail(w, 400, "BadDigest")
	case q.Has("location"):
		fmt.Fprint(w, "<LocationConstraint></LocationConstraint>")
	case q.Has("uploads") && r.Method == "GET":
		fmt.Fprint(w, "<ListMultipartUploadsResult>")
		for id := range s.Uploads {
			if k, _, _ := strings.Cut(id, "#"); strings.HasPrefix(k, q.Get("prefix")) {
				fmt.Fprintf(w, "<Upload><Key>%s</Key><UploadId>%s</UploadId></Upload>", text(k), text(id))
			}
		}
		fmt.Fprint(w, "</ListMultipartUploadsResult>")
	case q.Has("list-type"):
		s.list(w, q.Get("prefix"), q.Get("continuation-token"))
	case q.Has("uploads"):
		id := fmt.Sprintf("%s#%d", key, len(s.Uploads))
		s.Uploads[id] = map[int][]byte{}
		fmt.Fprintf(w, "<InitiateMultipartUploadResult><UploadId>%s</UploadId></InitiateMultipartUploadResult>", text(id))
	case q.Has("uploadId") && s.Uploads[q.Get("uploadId")] == nil:
		fail(w, 404, "NoSuchUpload")
	case q.Has("partNumber"):
		n, _ := strconv.Atoi(q.Get("partNumber"))
		s.Uploads[q.Get("uploadId")][n] = body
		w.Header().Set("ETag", etag)
	case q.Has("uploadId"):
		parts := s.Uploads[q.Get("uploadId")]
		delete(s.Uploads, q.Get("uploadId"))
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		var all []byte
		for _, n := range slices.Sorted(maps.Keys(parts)) {
			all = append(all, parts[n]...)
		}
		s.Files[key] = all
		fmt.Fprint(w, `<CompleteMultipartUploadResult><Bucket>films</Bucket><ETag>"x-1"</ETag></CompleteMultipartUploadResult>`)
	case r.Method == "PUT":
		s.Puts++
		s.Files[key] = body
		w.Header().Set("ETag", etag)
	case r.Method == "HEAD" && s.Files[key] != nil:
		w.Header().Set("ETag", etag)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.Header().Set("Content-Length", strconv.Itoa(len(s.Files[key])))
	default:
		fail(w, 404, "NoSuchKey")
	}
}

// One file per page, so callers have to ask for the rest
func (s *Server) list(w http.ResponseWriter, prefix, after string) {
	var keys []string
	for _, k := range slices.Sorted(maps.Keys(s.Files)) {
		if strings.HasPrefix(k, prefix) && k > after {
			keys = append(keys, k)
		}
	}
	fmt.Fprint(w, "<ListBucketResult>")
	if len(keys) > 0 {
		k := text(keys[0])
		fmt.Fprintf(w, "<IsTruncated>%t</IsTruncated><NextContinuationToken>%s</NextContinuationToken>", len(keys) > 1, k)
		fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>%d</Size></Contents>", k, len(s.Files[keys[0]]))
	}
	fmt.Fprint(w, "</ListBucketResult>")
}

// Uploads without HTTPS arrive in signed chunks
func read(r *http.Request) ([]byte, error) {
	if !strings.HasPrefix(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING-") {
		return io.ReadAll(r.Body)
	}
	in, out := bufio.NewReader(r.Body), bytes.Buffer{}
	for {
		line, err := in.ReadString('\n')
		if err != nil {
			return nil, err
		}
		size, _, _ := strings.Cut(strings.TrimSpace(line), ";")
		n, err := strconv.ParseInt(size, 16, 64)
		if err != nil {
			return nil, err
		}
		if n == 0 {
			io.Copy(io.Discard, in)
			return out.Bytes(), nil
		}
		if _, err := io.CopyN(&out, in, n); err != nil {
			return nil, err
		}
		in.Discard(2)
	}
}
