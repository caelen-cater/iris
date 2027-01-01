package remote

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/caelen-cater/iris/internal/config"
	"github.com/caelen-cater/iris/internal/library"
	"github.com/caelen-cater/iris/internal/netx"
)

type UnknownHost struct{ Fingerprint string }

func (e UnknownHost) Error() string {
	return "the server isn't trusted yet, if this is its key set host_key to " + e.Fingerprint
}

type Conn struct {
	ssh *ssh.Client
	ftp *sftp.Client
	dir string
}

func Dial(c config.Mirror) (*Conn, error) {
	addr := net.JoinHostPort(c.Host, strconv.Itoa(c.Port))
	check, algos, err := hostKey(c, addr)
	if err != nil {
		return nil, err
	}
	auth, done, err := authMethods(c)
	if err != nil {
		return nil, err
	}
	defer done()
	netx.Debugf("SFTP connecting to %s as %s", addr, c.User)
	sc, err := ssh.Dial("tcp", addr, &ssh.ClientConfig{
		User:              c.User,
		Auth:              auth,
		HostKeyCallback:   check,
		HostKeyAlgorithms: algos,
		ClientVersion:     "SSH-2.0-" + strings.ReplaceAll(netx.UserAgent(), "-", "_"),
		Timeout:           30 * time.Second,
	})
	if err != nil {
		return nil, err
	}
	fc, err := sftp.NewClient(sc)
	if err != nil {
		sc.Close()
		return nil, err
	}
	dir := c.Path
	if dir == "" {
		dir = "."
	}
	netx.Debugf("SFTP connected")
	return &Conn{ssh: sc, ftp: fc, dir: dir}, nil
}

// Alive checks a connection that may have been idle for hours
func (c *Conn) Alive() bool {
	ok := make(chan bool, 1)
	go func() {
		_, err := c.ftp.Getwd()
		ok <- err == nil
	}()
	select {
	case up := <-ok:
		return up
	case <-time.After(15 * time.Second):
		return false
	}
}

func (c *Conn) Close() {
	c.ftp.Close()
	c.ssh.Close()
}

func authMethods(c config.Mirror) ([]ssh.AuthMethod, func(), error) {
	var m []ssh.AuthMethod
	done := func() {}
	if c.Key() != "" {
		b, err := os.ReadFile(c.Key())
		if err != nil {
			return nil, done, err
		}
		k, err := ssh.ParsePrivateKey(b)
		var locked *ssh.PassphraseMissingError
		if errors.As(err, &locked) {
			return nil, done, errors.New("key_file has a passphrase, add it to your SSH agent instead")
		}
		if err != nil {
			return nil, done, fmt.Errorf("key_file: %w", err)
		}
		m = append(m, ssh.PublicKeys(k))
	}
	if c.Password != "" {
		m = append(m, ssh.Password(c.Password))
	}
	if len(m) == 0 {
		if s := os.Getenv("SSH_AUTH_SOCK"); s != "" {
			if conn, err := net.Dial("unix", s); err == nil {
				done = func() { conn.Close() }
				m = append(m, ssh.PublicKeysCallback(agent.NewClient(conn).Signers))
			}
		}
	}
	if len(m) == 0 {
		return nil, done, errors.New("SFTP needs a password, a key_file or an SSH agent")
	}
	return m, done, nil
}

func hostKey(c config.Mirror, addr string) (ssh.HostKeyCallback, []string, error) {
	if c.HostKey != "" {
		return func(_ string, _ net.Addr, k ssh.PublicKey) error {
			if got := ssh.FingerprintSHA256(k); got != c.HostKey {
				return fmt.Errorf("server key is %s but host_key is %s", got, c.HostKey)
			}
			return nil
		}, nil, nil
	}
	var known ssh.HostKeyCallback
	if home, err := os.UserHomeDir(); err == nil {
		known, err = knownhosts.New(filepath.Join(home, ".ssh", "known_hosts"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, nil, err
		}
	}
	if known == nil {
		return func(_ string, _ net.Addr, k ssh.PublicKey) error {
			return UnknownHost{ssh.FingerprintSHA256(k)}
		}, nil, nil
	}
	return func(host string, a net.Addr, k ssh.PublicKey) error {
		err := known(host, a, k)
		var ke *knownhosts.KeyError
		if errors.As(err, &ke) && len(ke.Want) == 0 {
			return UnknownHost{ssh.FingerprintSHA256(k)}
		}
		return err
	}, knownAlgos(known, addr), nil
}

// Only offer key types known_hosts has, or trusted servers look changed
func knownAlgos(known ssh.HostKeyCallback, addr string) []string {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		return nil
	}
	k, err := ssh.NewPublicKey(pub)
	if err != nil {
		return nil
	}
	var ke *knownhosts.KeyError
	if !errors.As(known(addr, &net.TCPAddr{IP: net.IPv4zero}, k), &ke) {
		return nil
	}
	var out []string
	for _, w := range ke.Want {
		if t := w.Key.Type(); t == ssh.KeyAlgoRSA {
			out = append(out, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
		} else {
			out = append(out, t)
		}
	}
	return out
}

// Upload under a temporary name, then rename
func (c *Conn) Put(ctx context.Context, local, rel string, p func(done, total int64)) error {
	stop := context.AfterFunc(ctx, c.Close)
	defer stop()
	err := c.put(local, path.Join(c.dir, filepath.ToSlash(rel)), p)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		return err
	}
	return nil
}

func (c *Conn) put(local, dest string, p func(done, total int64)) error {
	in, err := os.Open(local)
	if err != nil {
		return err
	}
	defer in.Close()
	st, err := in.Stat()
	if err != nil {
		return err
	}
	if err := c.ftp.MkdirAll(path.Dir(dest)); err != nil {
		return err
	}
	netx.Debugf("SFTP sending %s, %d bytes, to %s", local, st.Size(), dest)
	part := dest + ".part"
	out, err := c.ftp.Create(part)
	if err != nil {
		return err
	}
	_, err = out.ReadFromWithConcurrency(&counter{r: in, total: st.Size(), p: p}, 0)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		var rs os.FileInfo
		if rs, err = c.ftp.Stat(part); err == nil && rs.Size() != st.Size() {
			err = fmt.Errorf("uploaded %d of %d bytes", rs.Size(), st.Size())
		}
	}
	netx.Debugf("SFTP finished sending %s, error: %v", path.Base(dest), err)
	if err != nil {
		c.ftp.Remove(part)
		return err
	}
	if err := c.ftp.PosixRename(part, dest); err == nil {
		return nil
	}
	// Fall back to a plain rename
	c.ftp.Remove(dest)
	return c.ftp.Rename(part, dest)
}

type counter struct {
	r           io.Reader
	done, total int64
	p           func(done, total int64)
}

func (c *counter) Read(b []byte) (int, error) {
	n, err := c.r.Read(b)
	c.done += int64(n)
	if c.p != nil && n > 0 {
		c.p(c.done, c.total)
	}
	return n, err
}

func (c *Conn) Scan(ctx context.Context) (library.Index, error) {
	defer context.AfterFunc(ctx, c.Close)()
	var ix library.Index
	w := c.ftp.Walk(c.dir)
	for w.Step() {
		if err := w.Err(); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil
			}
			return nil, err
		}
		if w.Stat().IsDir() {
			continue
		}
		if e, ok := library.ParseName(w.Path()); ok {
			e.Path = strings.TrimPrefix(e.Path, path.Clean(c.dir)+"/")
			ix = append(ix, e)
		}
	}
	return ix, nil
}

// Write and remove a small file to check permissions
func (c *Conn) Test(context.Context) error {
	if err := c.ftp.MkdirAll(c.dir); err != nil {
		return fmt.Errorf("can't create %s: %w", c.dir, err)
	}
	p := path.Join(c.dir, ".iris-test")
	f, err := c.ftp.Create(p)
	if err != nil {
		return fmt.Errorf("can't write to %s: %w", c.dir, err)
	}
	f.Close()
	return c.ftp.Remove(p)
}
