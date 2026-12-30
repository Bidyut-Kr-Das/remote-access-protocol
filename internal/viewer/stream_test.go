package viewer

import (
	"image"
	"image/color"
	"image/draw"
	"testing"

	"rap/internal/h264"
)

// encode makes a synthetic stream: a gradient with fine lines and a white square that moves.
func encode(t *testing.T, w, h, n int) [][]byte {
	e, err := h264.NewEncoder(w, h, 30, 8000)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	var aus [][]byte
	for i := range n {
		for y := range h {
			for x := range w {
				img.SetRGBA(x, y, color.RGBA{uint8(255 * x / w), uint8(255 * y / h), 90, 255})
			}
		}
		for x := 0; x < w/4; x += 4 {
			draw.Draw(img, image.Rect(x, 0, x+2, h/4), image.White, image.Point{}, draw.Src)
		}
		draw.Draw(img, image.Rect(w/4+i*8, h/2, w/4+i*8+h/8, h/2+h/8), image.White, image.Point{}, draw.Src)
		au, err := e.Encode(img)
		if err != nil {
			t.Fatal(err)
		}
		aus = append(aus, au)
	}
	return aus
}
