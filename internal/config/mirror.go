package config

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Kinds of mirror
const (
	SFTP = "sftp"
	S3   = "s3"
)

// Mirror is somewhere finished files are sent
type Mirror struct {
	Name string `toml:"name"`
	Type string `toml:"type"`

	// SFTP only
	Host     string `toml:"host,omitempty"`
	Port     int    `toml:"port,omitzero"`
	User     string `toml:"user,omitempty"`
	Password string `toml:"password,omitempty"`
	KeyFile  string `toml:"key_file,omitempty"`
	HostKey  string `toml:"host_key,omitempty"`

	// S3 only
	Bucket    string `toml:"bucket,omitempty"`
	Endpoint  string `toml:"endpoint,omitempty"`
	Region    string `toml:"region,omitempty"`
	AccessKey string `toml:"access_key,omitempty"`
	SecretKey string `toml:"secret_key,omitempty"`

	Path string `toml:"path,omitempty"`
}

// Private key with ~ filled in
func (m Mirror) Key() string { return expand(m.KeyFile) }

type part struct {
	kind, key, help string // No kind means every mirror has it
	secret          bool
	ptr             func(*Mirror) any
	check           func(string) error
}

var parts = []part{
	{kind: SFTP, key: "host", help: "Address of the server", ptr: func(m *Mirror) any { return &m.Host }, check: notEmpty},
	{kind: SFTP, key: "port", help: "Port, usually 22", ptr: func(m *Mirror) any { return &m.Port }, check: between(1, 65535)},
	{kind: SFTP, key: "user", help: "User to log in as", ptr: func(m *Mirror) any { return &m.User }},
	{kind: SFTP, key: "password", help: "Password, or empty to use a key", secret: true, ptr: func(m *Mirror) any { return &m.Password }},
	{kind: SFTP, key: "key_file", help: "Private key file, or empty for your SSH agent", ptr: func(m *Mirror) any { return &m.KeyFile }},
	{kind: SFTP, key: "host_key", help: "Server fingerprint if it isn't in known_hosts", ptr: func(m *Mirror) any { return &m.HostKey }},
	{kind: S3, key: "bucket", help: "Name of the bucket", ptr: func(m *Mirror) any { return &m.Bucket }, check: notEmpty},
	{kind: S3, key: "endpoint", help: "Address of the service, or empty for AWS", ptr: func(m *Mirror) any { return &m.Endpoint }, check: func(s string) error {
		_, _, err := ParseEndpoint(s)
		return err
	}},
	{kind: S3, key: "region", help: "Usually found by itself", ptr: func(m *Mirror) any { return &m.Region }},
	{kind: S3, key: "access_key", help: "Access key, or keyID on B2", secret: true, ptr: func(m *Mirror) any { return &m.AccessKey }},
	{kind: S3, key: "secret_key", help: "Secret key, or applicationKey on B2", secret: true, ptr: func(m *Mirror) any { return &m.SecretKey }},
	{key: "path", help: "Folder to put files in", ptr: func(m *Mirror) any { return &m.Path }},
}

func (p part) field(mirror string) Field {
	return Field{Key: "mirrors." + mirror + "." + p.key, Help: p.help, Secret: p.secret, check: p.check, ptr: func(c *Config) any {
		i := slices.IndexFunc(c.Mirrors, func(m Mirror) bool { return m.Name == mirror && (p.kind == "" || p.kind == m.Type) })
		if i < 0 {
			return nil
		}
		// Copies of the config share this list
		c.Mirrors = slices.Clone(c.Mirrors)
		return p.ptr(&c.Mirrors[i])
	}}
}

// Fields lists its settings
func (m Mirror) Fields() (out []Field) {
	for _, p := range parts {
		if p.kind == "" || p.kind == m.Type {
			out = append(out, p.field(m.Name))
		}
	}
	return out
}

// Fields lists every setting, with the ones for each mirror
func (c Config) Fields() []Field {
	out := slices.Clone(Fields)
	for _, m := range c.Mirrors {
		out = append(out, m.Fields()...)
	}
	return out
}

var mirrorName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)

func (c Config) checkMirrors() error {
	seen := map[string]bool{}
	for _, m := range c.Mirrors {
		err := error(nil)
		switch {
		case !mirrorName.MatchString(m.Name):
			return fmt.Errorf("a mirror needs a name with only letters, numbers, - and _, not %q", m.Name)
		case seen[m.Name]:
			err = errors.New("there are two with this name")
		case m.Type != SFTP && m.Type != S3:
			err = errors.New("type should be sftp or s3")
		case m.Type == SFTP && m.Host == "":
			err = errors.New("host is missing")
		case m.Type == S3 && m.Bucket == "":
			err = errors.New("bucket is missing")
		}
		if err != nil {
			return fmt.Errorf("mirror %s: %w", m.Name, err)
		}
		seen[m.Name] = true
	}
	return nil
}

func (c *Config) AddMirror(m Mirror) error {
	next := *c
	next.Mirrors = append(slices.Clone(c.Mirrors), m)
	if err := next.checkMirrors(); err != nil {
		return err
	}
	*c = next
	return nil
}

// Version 2.0.0 had one server, in its own section
func (c *Config) moveSFTP() {
	old := c.Old
	c.Old = nil
	if old == nil || old.Host == "" {
		return
	}
	old.Name, old.Type = "sftp", SFTP
	for slices.ContainsFunc(c.Mirrors, func(m Mirror) bool { return m.Name == old.Name }) {
		old.Name += "-old"
	}
	c.Mirrors = append(c.Mirrors, *old)
}

// ParseEndpoint reads an S3 address with or without https:// on the front
func ParseEndpoint(s string) (host string, secure bool, err error) {
	if s == "" {
		return "", true, nil
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" {
		return "", false, errors.New("that isn't an S3 address, it should look like s3.us-west-004.backblazeb2.com")
	}
	if strings.Trim(u.Path, "/") != "" {
		return "", false, errors.New("leave the bucket off the end of the address, it has its own setting")
	}
	return u.Host, u.Scheme == "https", nil
}
