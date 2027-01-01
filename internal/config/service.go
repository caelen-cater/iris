package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Types of media Iris can get, and what to call them
var Types = []struct{ Key, Name string }{{"movies", "movies"}, {"tv", "TV shows"}}

// Service is somewhere to look for media
type Service struct {
	URL string `toml:"url"`
	// Empty for everything
	For string `toml:"for,omitempty"`
}

// UnmarshalTOML also takes the plain list of URLs this used to be
func (s *Service) UnmarshalTOML(v any) error {
	if u, ok := v.(string); ok {
		s.URL = u
		return nil
	}
	m, _ := v.(map[string]any)
	for k, x := range m {
		text, ok := x.(string)
		switch {
		case !ok:
			return fmt.Errorf("services: %s should be text in quotes", k)
		case k == "url":
			s.URL = text
		case k == "for":
			s.For = text
		default:
			return fmt.Errorf("services: unknown setting %q", k)
		}
	}
	if s.URL == "" {
		return errors.New("services: one of them has no url")
	}
	return nil
}

func (s Service) Name() string { return ServiceName(s.URL) }

// Has is if it's meant to have this type of media
func (s Service) Has(kind string) bool {
	return s.For == "" || slices.Contains(strings.Split(s.For, ", "), kind)
}

// Keys lists the types it's for
func (s Service) Keys() []string {
	out := []string{}
	for _, t := range Types {
		if s.Has(t.Key) {
			out = append(out, t.Key)
		}
	}
	return out
}

// Toggle starts or stops using it for one type
func (s *Service) Toggle(kind string) error {
	now := s.Keys()
	if i := slices.Index(now, kind); i >= 0 {
		now = slices.Delete(now, i, i+1)
	} else {
		now = append(now, kind)
	}
	switch len(now) {
	case 0:
		return errors.New("it wouldn't be used for anything, remove it instead")
	case len(Types):
		now = nil
	}
	s.For = strings.Join(now, ", ")
	return nil
}

// What says which media it's for
func (s Service) What() string {
	if s.For == "" {
		return "everything"
	}
	var out []string
	for _, t := range Types {
		if s.Has(t.Key) {
			out = append(out, t.Name)
		}
	}
	return strings.Join(out, " and ")
}

// ParseTypes reads a list like movies, tv, or nothing for everything
func ParseTypes(s string) (string, error) {
	var out, all []string
	for _, t := range Types {
		all = append(all, t.Key)
	}
	for _, x := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return r == ',' || r == ' ' }) {
		switch x {
		case "everything", "all":
			return "", nil
		case "movie", "film", "films":
			x = "movies"
		case "show", "shows", "series":
			x = "tv"
		}
		if !slices.Contains(all, x) {
			return "", fmt.Errorf("%q should be everything or a list of these: %s", x, strings.Join(all, ", "))
		}
		if !slices.Contains(out, x) {
			out = append(out, x)
		}
	}
	return strings.Join(out, ", "), nil
}

// Service finds one by its URL, -1 if it isn't there
func (c Config) Service(u string) int {
	return slices.IndexFunc(c.Services, func(s Service) bool { return s.URL == u })
}

// AddService puts one at the end, or the start
func (c *Config) AddService(s Service, first bool) error {
	if c.Service(s.URL) >= 0 {
		return fmt.Errorf("%s is already added", s.Name())
	}
	if len(strings.Fields(s.URL)) > 1 {
		return errors.New("add one URL at a time")
	}
	if err := checkServices(s.URL); err != nil {
		return err
	}
	if first {
		c.Services = append([]Service{s}, c.Services...)
	} else {
		c.Services = append(slices.Clone(c.Services), s)
	}
	return nil
}
