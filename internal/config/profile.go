package config

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// Apply a profile's settings over the normal ones
func (c Config) With(name string) (Config, error) {
	if name == "" {
		return c, nil
	}
	p, ok := c.Profiles[name]
	if !ok {
		if len(c.Profiles) == 0 {
			return c, fmt.Errorf("there's no profile called %q, make one with: iris config set quality 1080p --profile %s", name, name)
		}
		return c, fmt.Errorf("there's no profile called %q, you have %s", name, strings.Join(c.ProfileNames(), ", "))
	}
	for k, v := range p {
		f, err := profileField(k)
		if err == nil {
			err = f.Set(&c, fmt.Sprint(v))
		}
		if err != nil {
			return c, fmt.Errorf("profile %s: %s: %w", name, k, err)
		}
	}
	return c, nil
}

// Change applies settings for one download
func (c Config) Change(settings map[string]string) (Config, error) {
	for k, v := range settings {
		f, err := profileField(k)
		if err == nil {
			err = f.Set(&c, v)
		}
		if err != nil {
			return c, fmt.Errorf("%s: %w", k, err)
		}
	}
	return c, nil
}

func (c Config) ProfileNames() []string { return slices.Sorted(maps.Keys(c.Profiles)) }

// AddProfile makes one that's the same as normal until it's changed
func (c *Config) AddProfile(name string) error {
	if name == "" || strings.ContainsAny(name, " \t\n") {
		return errors.New("a profile needs a name without spaces")
	}
	if _, ok := c.Profiles[name]; ok {
		return fmt.Errorf("there's already a profile called %s", name)
	}
	c.Profiles = maps.Clone(c.Profiles)
	if c.Profiles == nil {
		c.Profiles = map[string]map[string]any{}
	}
	c.Profiles[name] = map[string]any{}
	return nil
}

// Describe a profile on one line
func (c Config) Describe(name string) string {
	var out []string
	for _, f := range Fields {
		if v, ok := c.Profiles[name][f.Key]; ok {
			out = append(out, fmt.Sprintf("%s=%v", f.Key, v))
		}
	}
	return strings.Join(out, ", ")
}

func profileField(key string) (Field, error) {
	f, err := FindField(key)
	if err == nil && !f.Profile {
		var can []string
		for _, x := range Fields {
			if x.Profile {
				can = append(can, x.Key)
			}
		}
		err = fmt.Errorf("this is the same for every download, a profile can change %s", strings.Join(can, ", "))
	}
	return f, err
}

// Save one setting to a profile, making it if it's new
func (c *Config) SetProfile(name, key, value string) error {
	if name == "" || strings.ContainsAny(name, " \t\n") {
		return errors.New("a profile needs a name without spaces")
	}
	f, err := profileField(key)
	if err != nil {
		return err
	}
	test := *c
	if err := f.Set(&test, value); err != nil {
		return err
	}
	p := maps.Clone(c.Profiles[name])
	if p == nil {
		p = map[string]any{}
	}
	p[key] = f.Get(test)
	if _, ok := f.ptr(&test).(*int); ok {
		p[key], _ = strconv.Atoi(f.Get(test))
	}
	c.Profiles = maps.Clone(c.Profiles)
	if c.Profiles == nil {
		c.Profiles = map[string]map[string]any{}
	}
	c.Profiles[name] = p
	return nil
}
