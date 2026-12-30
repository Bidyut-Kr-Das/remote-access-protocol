package capture

import (
	"image"
	"testing"
)

func TestScale(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 4, 2))
	for i, v := range []byte{0, 100, 200, 250, 0, 100, 200, 250} {
		copy(src.Pix[4*i:], []byte{v, 255 - v, 7, 255})
	}
	var dst *image.RGBA
	got := Scale(src, 2, 1, &dst)
	want := []byte{50, 205, 7, 255, 225, 30, 7, 255}
	for i := range want {
		if d := int(got.Pix[i]) - int(want[i]); d < -1 || d > 1 {
			t.Fatalf("%v, want %v", got.Pix, want)
		}
	}
	if Scale(src, 4, 2, &dst) != src {
		t.Error("same size was copied")
	}
}

func BenchmarkScale(b *testing.B) {
	src := image.NewRGBA(image.Rect(0, 0, 1920, 1200))
	var dst *image.RGBA
	for b.Loop() {
		Scale(src, 1280, 800, &dst)
	}
}
