package video

import (
	"slices"
	"strings"
	"testing"
)

func TestFind(t *testing.T) {
	for name, want := range map[string]string{
		"Film.2160p.HDR.x265":            "hdr10|hevc",
		"Film HDR10+ H.265":              "hdr10+,hdr10|hevc",
		"Film HDR10Plus HEVC":            "hdr10+,hdr10|hevc",
		"Film.DV.HDR10.AV1":              "dv,hdr10|av1",
		"Film Dolby.Vision h 264":        "dv|h264",
		"Film HLG VP9":                   "hlg|vp9",
		"Film.HDRip.AVC":                 "|h264",
		"Adventure dvd 1264 x2650 hdrx":  "|",
		"Film 1080p BluRay x264-GROUPDV": "|h264",
	} {
		got := strings.Join(HDR(name), ",") + "|" + strings.Join(Codecs(name), ",")
		if got != want {
			t.Errorf("%s: %s", name, got)
		}
	}
}

func TestParse(t *testing.T) {
	for in, want := range map[string][]string{"": nil, "Yes": {"yes"}, "false": {"no"}, "Dolby Vision, HDR": {"dv", "hdr10"}, "hdr10+,hdr10,hdr10": {"hdr10+", "hdr10"}} {
		if got, err := ParseHDR(in); err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: %v %v", in, got, err)
		}
	}
	if got, err := ParseCodecs("AV1, x265, h.265"); err != nil || !slices.Equal(got, []string{"av1", "hevc"}) {
		t.Errorf("%v %v", got, err)
	}
	if _, err := ParseHDR("shiny"); err == nil {
		t.Error("accepted nonsense")
	}
	if _, err := ParseCodecs("hevc, divx9"); err == nil {
		t.Error("accepted nonsense")
	}
}
