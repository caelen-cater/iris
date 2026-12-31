// Package poster draws pictures in a terminal
package poster

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/iterm2"
	"github.com/charmbracelet/x/ansi/kitty"
	_ "golang.org/x/image/webp"
)

// Way is how a terminal shows pictures
type Way int

const (
	Blocks Way = iota // Coloured characters, works everywhere
	Kitty
	ITerm
)

// Detect works out what this terminal can show
func Detect(env func(string) string) Way {
	term, program := env("TERM"), env("TERM_PROGRAM")
	switch {
	// Pictures don't get through these without changing their settings
	case env("TMUX") != "", env("STY") != "", strings.HasPrefix(term, "tmux"), strings.HasPrefix(term, "screen"):
		return Blocks
	case program == "iTerm.app", program == "WezTerm", env("LC_TERMINAL") == "iTerm2":
		return ITerm
	case strings.Contains(term, "kitty"), strings.Contains(term, "ghostty"), program == "ghostty", env("KITTY_WINDOW_ID") != "":
		return Kitty
	}
	return Blocks
}

// Picture keeps the file it came from, since some terminals take it as it is
type Picture struct {
	*image.RGBA
	file []byte
}

func Decode(b []byte) (*Picture, error) {
	c, _, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	if c.Width < 1 || c.Height < 1 || c.Width > 4000 || c.Height > 4000 {
		return nil, errors.New("picture is too big")
	}
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	p := &Picture{image.NewRGBA(image.Rect(0, 0, c.Width, c.Height)), b}
	draw.Draw(p.RGBA, p.Bounds(), img, img.Bounds().Min, draw.Src)
	return p, nil
}

// Fit is how many columns and rows a picture takes up inside a space
func Fit(img *Picture, cols, rows int) (int, int) {
	b := img.Bounds()
	// Characters are about twice as tall as they are wide
	if w := rows * 2 * b.Dx() / b.Dy(); w <= cols {
		return max(w, 1), rows
	}
	return cols, max(cols*b.Dy()/b.Dx()/2, 1)
}

// Every character is split into this many dots to find the closest shape
const across, down = 4, 8

type shape struct {
	char rune
	fill func(x, y int) bool
}

var shapes = []shape{
	{' ', func(x, y int) bool { return false }},
	{'▁', func(x, y int) bool { return y >= 7 }},
	{'▂', func(x, y int) bool { return y >= 6 }},
	{'▃', func(x, y int) bool { return y >= 5 }},
	{'▄', func(x, y int) bool { return y >= 4 }},
	{'▅', func(x, y int) bool { return y >= 3 }},
	{'▆', func(x, y int) bool { return y >= 2 }},
	{'▇', func(x, y int) bool { return y >= 1 }},
	{'▎', func(x, y int) bool { return x < 1 }},
	{'▌', func(x, y int) bool { return x < 2 }},
	{'▊', func(x, y int) bool { return x < 3 }},
	{'▘', func(x, y int) bool { return x < 2 && y < 4 }},
	{'▝', func(x, y int) bool { return x >= 2 && y < 4 }},
	{'▖', func(x, y int) bool { return x < 2 && y >= 4 }},
	{'▗', func(x, y int) bool { return x >= 2 && y >= 4 }},
	{'▚', func(x, y int) bool { return (x < 2) == (y < 4) }},
}

type colour [3]float64

func (c *colour) add(o colour) {
	for i := range c {
		c[i] += o[i]
	}
}

func (c colour) over(n float64) colour { return colour{c[0] / n, c[1] / n, c[2] / n} }

func (c colour) exact() string {
	return fmt.Sprintf("2;%d;%d;%d", int(c[0]+.5), int(c[1]+.5), int(c[2]+.5))
}

// Out of 256, which are 6 steps of each colour and then 24 greys
func (c colour) closest() string {
	n, near := 16, colour{}
	for i, v := range c {
		step := 0
		if v >= 48 {
			step = int(min((v-35)/40, 5))
		}
		if step > 0 {
			near[i] = float64(55 + step*40)
		}
		n += step * []int{36, 6, 1}[i]
	}
	off := func(o colour) float64 { return colour{c[0] - o[0], c[1] - o[1], c[2] - o[2]}.square() }
	g := max(0, min(23, int(((c[0]+c[1]+c[2])/3-3)/10)))
	if v := float64(8 + g*10); off(colour{v, v, v}) < off(near) {
		n = 232 + g
	}
	return fmt.Sprintf("5;%d", n)
}

func (c colour) square() float64 { return c[0]*c[0] + c[1]*c[1] + c[2]*c[2] }

// Draw a picture with two colours in every character, few is for terminals with only 256
func Draw(img *Picture, cols, rows int, few bool) []string {
	name := colour.exact
	if few {
		name = colour.closest
	}
	dots := shrink(img, cols*across, rows*down)
	out := make([]string, rows)
	for row := range out {
		var line strings.Builder
		for col := range cols {
			var all colour
			for y := range down {
				for x := range across {
					all.add(dots[(row*down+y)*cols*across+col*across+x])
				}
			}
			// The closest shape is the one where both sides are most even
			best, most, front := shapes[0], -1.0, colour{}
			size := 0
			for _, s := range shapes {
				var in colour
				n := 0
				for y := range down {
					for x := range across {
						if s.fill(x, y) {
							in.add(dots[(row*down+y)*cols*across+col*across+x])
							n++
						}
					}
				}
				rest := colour{all[0] - in[0], all[1] - in[1], all[2] - in[2]}
				score := rest.square() / float64(across*down-n)
				if n > 0 {
					score += in.square() / float64(n)
				}
				if score > most+1e-6 {
					best, most, front, size = s, score, in, n
				}
			}
			back := colour{all[0] - front[0], all[1] - front[1], all[2] - front[2]}
			line.WriteString("\x1b[48;" + name(back.over(float64(across*down-size))))
			if size > 0 {
				line.WriteString(";38;" + name(front.over(float64(size))))
			}
			line.WriteString("m" + string(best.char))
		}
		out[row] = line.String() + "\x1b[0m"
	}
	return out
}

// Shrink a picture by averaging, straight to numbers
func shrink(img *Picture, w, h int) []colour {
	b := img.Bounds()
	out := make([]colour, w*h)
	for y := range h {
		top := b.Min.Y + y*b.Dy()/h
		bottom := max(b.Min.Y+(y+1)*b.Dy()/h, top+1)
		for x := range w {
			left := b.Min.X + x*b.Dx()/w
			right := max(b.Min.X+(x+1)*b.Dx()/w, left+1)
			var sum colour
			for py := top; py < bottom; py++ {
				for px := left; px < right; px++ {
					d := img.RGBAAt(px, py)
					sum.add(colour{float64(d.R), float64(d.G), float64(d.B)})
				}
			}
			n := float64((bottom - top) * (right - left))
			out[y*w+x] = colour{sum[0] / n, sum[1] / n, sum[2] / n}
		}
	}
	return out
}

// Number the picture gets in kitty, any will do
const id = 73

// SendKitty gives the picture to the terminal, ready for Spaces to show
func SendKitty(img *Picture, cols, rows int) string {
	var b bytes.Buffer
	err := kitty.EncodeGraphics(&b, img.RGBA, &kitty.Options{Action: kitty.TransmitAndPut, Format: kitty.PNG, Transmission: kitty.Direct, ID: id, Quiet: 2, Columns: cols, Rows: rows, VirtualPlacement: true, Chunk: true})
	if err != nil {
		return ""
	}
	return b.String()
}

// Spaces that kitty swaps for the picture, so it moves and disappears like text
func Spaces(cols, rows int) []string {
	out := make([]string, rows)
	for y := range out {
		var line strings.Builder
		fmt.Fprintf(&line, "\x1b[38;5;%dm", id)
		for x := range cols {
			line.WriteString(string([]rune{kitty.Placeholder, kitty.Diacritic(y), kitty.Diacritic(x)}))
		}
		out[y] = line.String() + "\x1b[0m"
	}
	return out
}

// ForgetKitty frees the picture
func ForgetKitty() string {
	return ansi.KittyGraphics(nil, "a=d", "d=I", fmt.Sprintf("i=%d", id), "q=2")
}

// SendITerm draws the picture over the top of what's there, x and y start from 0
func SendITerm(img *Picture, x, y, cols, rows int) string {
	f := iterm2.File{Size: int64(len(img.file)), Width: iterm2.Cells(cols), Height: iterm2.Cells(rows), Inline: true, DoNotMoveCursor: true,
		Content: []byte(base64.StdEncoding.EncodeToString(img.file))}
	return ansi.SaveCursor + ansi.CursorPosition(x+1, y+1) + ansi.ITerm2(f) + ansi.RestoreCursor
}
