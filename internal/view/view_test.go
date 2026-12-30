package view

import (
	"image"
	"testing"
)

func TestPlace(t *testing.T) {
	for _, c := range []struct {
		iw, ih, ww, wh int
		want           image.Rectangle
	}{
		{1920, 1080, 1920, 1080, image.Rect(0, 0, 1920, 1080)},
		{1920, 1080, 960, 1080, image.Rect(0, 270, 960, 810)},
		{100, 100, 301, 200, image.Rect(50, 0, 250, 200)},
		{1920, 1080, 0, 100, image.Rectangle{}},
	} {
		if got := Place(c.iw, c.ih, c.ww, c.wh); got != c.want {
			t.Errorf("%v: got %v", c, got)
		}
	}
}

func TestMap(t *testing.T) {
	r := image.Rect(0, 270, 960, 810)
	check := func(cx, cy int, wx, wy uint16, in bool) {
		if x, y, ok := Map(cx, cy, r, 1920, 1080); x != wx || y != wy || ok != in {
			t.Errorf("%d,%d: got %d,%d %v", cx, cy, x, y, ok)
		}
	}
	check(10, 300, 20, 60, true)
	check(10, 10, 20, 0, false)       // bar above
	check(959, 809, 1918, 1078, true) // last pixel
	check(5000, -5, 1919, 0, false)   // dragged outside
	if _, _, ok := Map(0, 0, image.Rectangle{}, 1920, 1080); ok {
		t.Error("empty picture")
	}
}
