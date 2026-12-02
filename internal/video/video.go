package video

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

type kind struct {
	name  string
	other []string
	find  *regexp.Regexp
}

var hdr = []kind{
	{"dv", []string{"dovi", "dolbyvision"}, regexp.MustCompile(`(?i)\b(dv|dovi|dolby[ ._-]?vision)\b`)},
	{"hdr10+", []string{"hdr10plus"}, regexp.MustCompile(`(?i)\bhdr10(\+|[ ._-]?plus\b)`)},
	// HDR10+ files play as HDR10 too
	{"hdr10", []string{"hdr"}, regexp.MustCompile(`(?i)\bhdr(10([ ._-]?plus)?)?\b`)},
	{"hlg", nil, regexp.MustCompile(`(?i)\bhlg\b`)},
}

var codecs = []kind{
	{"av1", nil, regexp.MustCompile(`(?i)\bav1\b`)},
	{"hevc", []string{"h265", "h.265", "x265"}, regexp.MustCompile(`(?i)\b(hevc|(x|h[ ._]?)265)\b`)},
	{"h264", []string{"h.264", "x264", "avc"}, regexp.MustCompile(`(?i)\b(avc|(x|h[ ._]?)264)\b`)},
	{"vp9", nil, regexp.MustCompile(`(?i)\bvp9\b`)},
}

func parse(s string, all []kind) ([]string, error) {
	var out, can []string
	for _, k := range all {
		can = append(can, k.name)
	}
	for _, w := range strings.Split(s, ",") {
		w = strings.ToLower(strings.ReplaceAll(w, " ", ""))
		if w == "" {
			continue
		}
		i := slices.IndexFunc(all, func(k kind) bool { return k.name == w || slices.Contains(k.other, w) })
		if i < 0 {
			return nil, fmt.Errorf("%q isn't one Iris knows, use %s", w, strings.Join(can, ", "))
		}
		if !slices.Contains(out, all[i].name) {
			out = append(out, all[i].name)
		}
	}
	return out, nil
}

func find(s string, all []kind) (out []string) {
	for _, k := range all {
		if k.find.MatchString(s) {
			out = append(out, k.name)
		}
	}
	return out
}

func ParseCodecs(s string) ([]string, error) { return parse(s, codecs) }

// ParseHDR reads yes, no or a list like "dv, hdr10"
func ParseHDR(s string) ([]string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "yes", "true":
		return []string{"yes"}, nil
	case "no", "false":
		return []string{"no"}, nil
	}
	out, err := parse(s, hdr)
	if err != nil {
		return nil, fmt.Errorf("%w, or just yes or no", err)
	}
	return out, nil
}

func Codecs(s string) []string { return find(s, codecs) }

func HDR(s string) []string { return find(s, hdr) }
