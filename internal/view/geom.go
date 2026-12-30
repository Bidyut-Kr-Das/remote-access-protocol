// Package view holds the viewer's pure picture geometry.
package view

import (
	"image"
	"math"
)

// Place letterboxes an iw x ih picture into a ww x wh window on whole pixels. It is empty for bad sizes.
func Place(iw, ih, ww, wh int) image.Rectangle {
	if iw <= 0 || ih <= 0 || ww <= 0 || wh <= 0 {
		return image.Rectangle{}
	}
	s := min(float64(ww)/float64(iw), float64(wh)/float64(ih))
	w, h := max(int(math.Round(float64(iw)*s)), 1), max(int(math.Round(float64(ih)*s)), 1)
	x, y := (ww-w)/2, (wh-h)/2
	return image.Rect(x, y, x+w, y+h)
}

// Map turns a window position into a position on a sw x sh screen shown in r. The result is always on
// the screen; inside is false when the position was not on the picture.
func Map(cx, cy int, r image.Rectangle, sw, sh int) (x, y uint16, inside bool) {
	if r.Empty() || sw <= 0 || sh <= 0 {
		return 0, 0, false
	}
	at := func(p, size, n int) uint16 { return uint16(min(max((p*n)/size, 0), n-1, 0xffff)) }
	return at(cx-r.Min.X, r.Dx(), sw), at(cy-r.Min.Y, r.Dy(), sh), image.Pt(cx, cy).In(r)
}
