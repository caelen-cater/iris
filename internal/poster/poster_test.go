package poster

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math/rand/v2"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func split(w, h int, second func(x, y int) bool) *Picture {
	m := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			m.Set(x, y, color.RGBA{200, 0, 0, 255})
			if second(x, y) {
				m.Set(x, y, color.RGBA{0, 0, 200, 255})
			}
		}
	}
	return &Picture{m, []byte("FILE")}
}

func TestDraw(t *testing.T) {
	// One character, blue in one part of it
	for want, second := range map[string]func(x, y int) bool{
		" ": func(x, y int) bool { return false },
		"▄": func(x, y int) bool { return y >= 32 },
		"▌": func(x, y int) bool { return x < 16 },
		"▝": func(x, y int) bool { return x >= 16 && y < 32 },
		"▁": func(x, y int) bool { return y >= 56 },
	} {
		got := Draw(split(32, 64, second), 1, 1, false)
		if len(got) != 1 || ansi.Strip(got[0]) != want || !strings.Contains(got[0], "2;200;0;0") || strings.Contains(got[0], "2;0;0;200") != (want != " ") {
			t.Errorf("wanted %q, got %q", want, got)
		}
	}
	for _, size := range [][2]int{{1, 1}, {7, 3}, {40, 30}, {200, 90}} {
		for name, lines := range map[string][]string{
			"blocks": Draw(split(33, 17, func(x, y int) bool { return x > y }), size[0], size[1], false), "kitty": Spaces(size[0], size[1]),
		} {
			if len(lines) != size[1] {
				t.Errorf("%s %v has %d lines", name, size, len(lines))
			}
			for _, l := range lines {
				if lipgloss.Width(l) != size[0] {
					t.Errorf("%s %v is %d wide", name, size, lipgloss.Width(l))
				}
			}
		}
	}
}

func TestFit(t *testing.T) {
	poster := split(342, 513, func(x, y int) bool { return false })
	for in, want := range map[[2]int][2]int{{40, 18}: {24, 18}, {20, 30}: {20, 15}, {1, 1}: {1, 1}, {400, 3}: {4, 3}} {
		if w, h := Fit(poster, in[0], in[1]); w != want[0] || h != want[1] {
			t.Errorf("%v gave %d %d", in, w, h)
		}
	}
	if w, h := Fit(split(4000, 1, func(x, y int) bool { return false }), 10, 10); w != 10 || h != 1 {
		t.Error(w, h)
	}
}

func TestDetect(t *testing.T) {
	for in, want := range map[string]Way{
		"TERM=xterm-256color": Blocks, "TERM=xterm-kitty": Kitty, "TERM=xterm-ghostty": Kitty, "TERM_PROGRAM=iTerm.app": ITerm,
		"TERM_PROGRAM=WezTerm": ITerm, "LC_TERMINAL=iTerm2": ITerm, "TERM_PROGRAM=Apple_Terminal": Blocks,
		"TERM_PROGRAM=iTerm.app TMUX=/tmp/x": Blocks, "TERM=tmux-256color KITTY_WINDOW_ID=1": Blocks,
	} {
		env := map[string]string{}
		for _, kv := range strings.Fields(in) {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		if got := Detect(func(k string) string { return env[k] }); got != want {
			t.Errorf("%s gave %d", in, got)
		}
	}
}

func TestDecode(t *testing.T) {
	var b bytes.Buffer
	png.Encode(&b, split(4, 4, func(x, y int) bool { return true }).RGBA)
	if img, err := Decode(b.Bytes()); err != nil || img.Bounds().Dx() != 4 {
		t.Error(err)
	}
	b.Reset()
	png.Encode(&b, image.NewGray(image.Rect(0, 0, 5000, 1)))
	for _, bad := range [][]byte{nil, []byte("<html>"), b.Bytes()} {
		if _, err := Decode(bad); err == nil {
			t.Error("read something that isn't a poster")
		}
	}
}

func TestSending(t *testing.T) {
	img := split(300, 450, func(x, y int) bool { return rand.IntN(2) == 0 })
	k := SendKitty(img, 20, 15)
	for _, want := range []string{"i=73", "U=1", "c=20", "r=15", "q=2", "f=100", "m=0"} {
		if !strings.Contains(k, want) {
			t.Errorf("kitty is missing %s", want)
		}
	}
	if n := strings.Count(k, "\x1b_G"); n < 2 {
		t.Errorf("sent in %d parts", n)
	}
	if s := SendITerm(img, 2, 3, 20, 15); !strings.Contains(s, "\x1b[4;3H") || !strings.Contains(s, "inline=1") || !strings.Contains(s, ":RklMRQ==") || !strings.Contains(s, "width=20;height=15") {
		t.Errorf("%.80q", s)
	}
}

func TestClosest(t *testing.T) {
	for in, want := range map[colour]string{
		{0, 0, 0}: "5;16", {255, 255, 255}: "5;231", {255, 0, 0}: "5;196", {0, 95, 135}: "5;24", {60, 60, 60}: "5;237", {61, 60, 58}: "5;237", {9, 8, 7}: "5;232", {120, 118, 121}: "5;243",
	} {
		if got := in.closest(); got != want {
			t.Errorf("%v gave %s", in, got)
		}
	}
}
