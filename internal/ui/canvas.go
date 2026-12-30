package ui

import (
	"bytes"
	_ "embed"
	"image"
	"image/color"
	"math"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"
)

// IBM Plex Sans, SIL Open Font License: font/LICENSE.txt.
var (
	//go:embed font/IBMPlexSans-Regular.ttf
	regularTTF []byte
	//go:embed font/IBMPlexSans-Medium.ttf
	mediumTTF []byte
	//go:embed font/IBMPlexSans-SemiBold.ttf
	semiTTF []byte

	sources = [3]*text.GoTextFaceSource{source(regularTTF), source(mediumTTF), source(semiTTF)}
	faces   = map[faceKey]*text.GoTextFace{}
)

const (
	regular = iota
	medium
	semi
)

func source(ttf []byte) *text.GoTextFaceSource {
	s, err := text.NewGoTextFaceSource(bytes.NewReader(ttf))
	if err != nil {
		panic(err) // the embedded file is broken
	}
	return s
}

type style struct {
	size    float64
	weight  int
	tabular bool
}

type faceKey struct {
	style
	scale float64
}

// face is only used from the game loop, so the cache needs no lock.
func face(st style, scale float64) *text.GoTextFace {
	k := faceKey{st, scale}
	f := faces[k]
	if f == nil {
		f = &text.GoTextFace{Source: sources[st.weight], Size: st.size * scale}
		if st.tabular {
			f.SetFeature(text.MustParseTag("tnum"), 1)
		}
		faces[k] = f
	}
	return f
}

// textWidth is in logical pixels.
func textWidth(s string, st style) float64 { return text.Advance(s, face(st, 1)) }

// wrap splits s into lines no wider than w.
func wrap(s string, st style, w float64) (lines []string) {
	line := ""
	for _, word := range bytes.Fields([]byte(s)) {
		next := string(word)
		if line != "" {
			next = line + " " + next
		}
		if line != "" && textWidth(next, st) > w {
			lines = append(lines, line)
			next = string(word)
		}
		line = next
	}
	return append(lines, line)
}

func ellipsis(s string, st style, w float64) string {
	if textWidth(s, st) <= w {
		return s
	}
	r := []rune(s)
	for len(r) > 0 && textWidth(string(r)+"…", st) > w {
		r = r[:len(r)-1]
	}
	return string(r) + "…"
}

type rect struct{ x, y, w, h float64 }

func (r rect) has(x, y float64) bool { return x >= r.x && x < r.x+r.w && y >= r.y && y < r.y+r.h }
func (r rect) grow(d float64) rect   { return rect{r.x - d, r.y - d, r.w + 2*d, r.h + 2*d} }
func (r rect) scaled(k float64) rect {
	return rect{r.x + r.w*(1-k)/2, r.y + r.h*(1-k)/2, r.w * k, r.h * k}
}

// canvas draws in logical pixels onto a device-pixel image. A nil dst draws nothing,
// which lets layout run without a window.
type canvas struct {
	dst       *ebiten.Image
	s         float64
	alpha, dy float64
}

func rgb(v uint32) color.NRGBA { return color.NRGBA{uint8(v >> 16), uint8(v >> 8), uint8(v), 255} }

func fade(c color.NRGBA, a float64) color.NRGBA {
	c.A = uint8(float64(c.A)*min(max(a, 0), 1) + .5)
	return c
}

func mix(a, b color.NRGBA, t float64) color.NRGBA {
	f := func(x, y uint8) uint8 { return uint8(float64(x) + (float64(y)-float64(x))*t + .5) }
	return color.NRGBA{f(a.R, b.R), f(a.G, b.G), f(a.B, b.B), f(a.A, b.A)}
}

// faded returns the canvas at part opacity, shifted down by dy.
func (c canvas) faded(alpha, dy float64) *canvas {
	c.alpha *= alpha
	c.dy += dy
	return &c
}

func (c *canvas) off() bool { return c.dst == nil || c.alpha <= .003 }

// clip limits drawing to r.
func (c canvas) clip(r rect) *canvas {
	if c.dst != nil {
		b := image.Rect(int(r.x*c.s), int((r.y+c.dy)*c.s), int(math.Ceil((r.x+r.w)*c.s)), int(math.Ceil((r.y+c.dy+r.h)*c.s)))
		c.dst = c.dst.SubImage(b).(*ebiten.Image)
	}
	return &c
}

func (c *canvas) pt(x, y float64) (float32, float32) {
	return float32(x * c.s), float32((y + c.dy) * c.s)
}

func (c *canvas) options(clr color.NRGBA) *vector.DrawPathOptions {
	op := &vector.DrawPathOptions{AntiAlias: true}
	op.ColorScale.ScaleWithColor(fade(clr, c.alpha))
	return op
}

func (c *canvas) fill(p *vector.Path, clr color.NRGBA) {
	vector.FillPath(c.dst, p, nil, c.options(clr))
}

func (c *canvas) stroke(p *vector.Path, w float64, clr color.NRGBA) {
	op := &vector.StrokeOptions{Width: float32(w * c.s), LineCap: vector.LineCapRound, LineJoin: vector.LineJoinRound}
	vector.StrokePath(c.dst, p, op, c.options(clr))
}

func (c *canvas) path(r rect, radius float64) *vector.Path {
	x0, y0 := c.pt(r.x, r.y)
	x1, y1 := c.pt(r.x+r.w, r.y+r.h)
	d := float32(max(min(radius, r.w/2, r.h/2), 0) * c.s)
	p := &vector.Path{}
	p.MoveTo(x0+d, y0)
	p.LineTo(x1-d, y0)
	p.ArcTo(x1, y0, x1, y0+d, d)
	p.LineTo(x1, y1-d)
	p.ArcTo(x1, y1, x1-d, y1, d)
	p.LineTo(x0+d, y1)
	p.ArcTo(x0, y1, x0, y1-d, d)
	p.LineTo(x0, y0+d)
	p.ArcTo(x0, y0, x0+d, y0, d)
	p.Close()
	return p
}

func (c *canvas) box(r rect, radius float64, clr color.NRGBA) {
	switch {
	case c.off() || r.w <= 0 || r.h <= 0:
	case radius == 0:
		// The anti-aliased path left the window's right edge half covered at 250%.
		c.line(r.x, r.y, r.w, r.h, clr)
	default:
		c.fill(c.path(r, radius), clr)
	}
}

// border strokes inside r, like a CSS border.
func (c *canvas) border(r rect, radius, w float64, clr color.NRGBA) {
	if !c.off() {
		c.stroke(c.path(r.grow(-w/2), radius-w/2), w, clr)
	}
}

// line fills a square-cornered rule or area on whole device pixels.
func (c *canvas) line(x, y, w, h float64, clr color.NRGBA) {
	if c.off() {
		return
	}
	px, py := math.Round(x*c.s), math.Round((y+c.dy)*c.s)
	vector.FillRect(c.dst, float32(px), float32(py), float32(max(math.Round(w*c.s), 1)), float32(max(math.Round(h*c.s), 1)), fade(clr, c.alpha), false)
}

func (c *canvas) dot(x, y, r float64, clr color.NRGBA) {
	c.box(rect{x - r, y - r, 2 * r, 2 * r}, r, clr)
}

// arc strokes clockwise from a0 to a1, in radians from the positive x axis.
func (c *canvas) arc(x, y, r, a0, a1, w float64, clr color.NRGBA) {
	if c.off() {
		return
	}
	px, py := c.pt(x, y)
	p := &vector.Path{}
	p.Arc(px, py, float32(r*c.s), float32(a0), float32(a1), vector.Clockwise)
	c.stroke(p, w, clr)
}

// text draws one line centred in a CSS line box of height lh, and returns its width.
func (c *canvas) text(s string, x, y, lh float64, st style, clr color.NRGBA) float64 {
	if c.off() || s == "" {
		return textWidth(s, st)
	}
	f := face(st, c.s)
	m := f.Metrics()
	op := &text.DrawOptions{}
	// Whole pixels keep the glyphs sharp.
	op.GeoM.Translate(math.Round(x*c.s), math.Round((y+c.dy)*c.s+(lh*c.s-m.HAscent-m.HDescent)/2))
	op.ColorScale.ScaleWithColor(fade(clr, c.alpha))
	text.Draw(c.dst, s, f, op)
	return textWidth(s, st)
}

func (c *canvas) centered(s string, r rect, st style, clr color.NRGBA) {
	c.text(s, r.x+(r.w-textWidth(s, st))/2, r.y, r.h, st, clr)
}

type icon int

const (
	iconCopy icon = iota
	iconCheck
	iconRefresh
	iconEye
	iconSwitch
	iconEdit
	iconRemove
)

// icon draws one of the mock-up's 24x24 icons centred on (cx, cy), size pixels wide.
func (c *canvas) icon(i icon, cx, cy, size, weight, turn float64, clr color.NRGBA) {
	if c.off() {
		return
	}
	k := size / 24
	sin, cos := math.Sincos(turn)
	p := &vector.Path{}
	at := func(x, y float64) (float32, float32) {
		x, y = (x-12)*k, (y-12)*k
		return c.pt(cx+x*cos-y*sin, cy+x*sin+y*cos)
	}
	move := func(x, y float64) { p.MoveTo(at(x, y)) }
	line := func(xy ...float64) {
		for j := 0; j < len(xy); j += 2 {
			p.LineTo(at(xy[j], xy[j+1]))
		}
	}
	cubic := func(x1, y1, x2, y2, x, y float64) {
		a, b := at(x1, y1)
		d, e := at(x2, y2)
		f, g := at(x, y)
		p.CubicTo(a, b, d, e, f, g)
	}
	switch i {
	case iconCopy:
		move(9, 9)
		line(20, 9, 20, 20, 9, 20, 9, 9)
		move(5, 15)
		line(4, 15, 4, 4, 15, 4, 15, 5)
	case iconCheck:
		move(5, 12)
		line(10, 17, 19, 7)
	case iconRefresh:
		// Three quarters of a circle and a bit, from the arrow head round to its tail.
		const x, y = 12.03, 11.68
		from, to := math.Atan2(5.32, 5.97), 2*math.Pi+math.Atan2(-.68, 7.97)
		for j := range 33 {
			s, co := math.Sincos(from + (to-from)*float64(j)/32)
			if j == 0 {
				move(x+8*co, y+8*s)
			} else {
				line(x+8*co, y+8*s)
			}
		}
		move(20, 5)
		line(20, 11, 14, 11)
	case iconEye:
		move(2, 12)
		cubic(2, 12, 6, 5, 12, 5)
		cubic(18, 5, 22, 12, 22, 12)
		cubic(22, 12, 18, 19, 12, 19)
		cubic(6, 19, 2, 12, 2, 12)
		p.Close()
		move(15, 12)
		cubic(15, 13.66, 13.66, 15, 12, 15)
		cubic(10.34, 15, 9, 13.66, 9, 12)
		cubic(9, 10.34, 10.34, 9, 12, 9)
		cubic(13.66, 9, 15, 10.34, 15, 12)
	case iconSwitch:
		move(4, 8)
		line(19, 8)
		move(15, 4)
		line(19, 8, 15, 12)
		move(20, 16)
		line(5, 16)
		move(9, 12)
		line(5, 16, 9, 20)
	case iconEdit:
		move(4, 20)
		line(8, 20, 19, 9, 15, 5, 4, 16, 4, 20)
		move(13, 7)
		line(17, 11)
	case iconRemove:
		move(6, 6)
		line(18, 18)
		move(18, 6)
		line(6, 18)
	}
	c.stroke(p, weight*k, clr)
}
