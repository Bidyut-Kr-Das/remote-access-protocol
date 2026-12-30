package h264

import (
	"bytes"
	"image"
	"math/rand"
	"testing"
)

// The original scalar conversions, kept as the reference.
// rgbaToNV12 writes img into dst as NV12 (BT.601 limited range) of size pw×ph,
// replicating edge pixels into the padding. dst must hold pw*ph*3/2 bytes;
// pw and ph must be even and >= the image size.
func refToNV12(img *image.RGBA, pw, ph int, dst []byte) {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	pix, st := img.Pix, img.Stride
	for y := 0; y < ph; y++ {
		row := pix[min(y, h-1)*st:]
		d := dst[y*pw : y*pw+pw]
		for x := 0; x < w; x++ {
			r, g, b := int(row[4*x]), int(row[4*x+1]), int(row[4*x+2])
			d[x] = uint8((66*r+129*g+25*b+128)>>8 + 16)
		}
		for x := w; x < pw; x++ {
			d[x] = d[w-1]
		}
	}
	uv := dst[pw*ph:]
	for y := 0; y < ph/2; y++ {
		r0 := pix[min(2*y, h-1)*st:]
		r1 := pix[min(2*y+1, h-1)*st:]
		d := uv[y*pw : y*pw+pw]
		for x := 0; x < pw/2; x++ {
			i0, i1 := 4*min(2*x, w-1), 4*min(2*x+1, w-1)
			r := int(r0[i0]) + int(r0[i1]) + int(r1[i0]) + int(r1[i1])
			g := int(r0[i0+1]) + int(r0[i1+1]) + int(r1[i0+1]) + int(r1[i1+1])
			b := int(r0[i0+2]) + int(r0[i1+2]) + int(r1[i0+2]) + int(r1[i1+2])
			// Sums of 4 pixels: shift by 10 instead of 8 to average.
			d[2*x] = uint8((-38*r-74*g+112*b+512)>>10 + 128)
			d[2*x+1] = uint8((112*r-94*g-18*b+512)>>10 + 128)
		}
	}
}

// nv12ToRGBA converts the top-left w×h of an NV12 buffer whose Y plane is
// stride bytes wide and rows lines tall (UV plane follows at stride*rows).
func refToRGBA(src []byte, stride, rows, w, h int) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	uv := src[stride*rows:]
	for y := 0; y < h; y++ {
		ys := src[y*stride:]
		us := uv[(y/2)*stride:]
		d := img.Pix[y*img.Stride:]
		for x := 0; x < w; x++ {
			c := 298 * (int(ys[x]) - 16)
			u, v := int(us[x&^1])-128, int(us[x|1])-128
			d[4*x] = refClip((c + 409*v + 128) >> 8)
			d[4*x+1] = refClip((c - 100*u - 208*v + 128) >> 8)
			d[4*x+2] = refClip((c + 516*u + 128) >> 8)
			d[4*x+3] = 255
		}
	}
	return img
}

func refClip(v int) uint8 { return uint8(min(max(v, 0), 255)) }

func TestConvertMatchesReference(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for _, c := range [][2]int{{1, 1}, {2, 2}, {3, 5}, {17, 9}, {64, 64}, {641, 361}, {1280, 720}, {1921, 1081}} {
		w, h := c[0], c[1]
		big := image.NewRGBA(image.Rect(0, 0, w+6, h+4))
		r.Read(big.Pix)
		img := big.SubImage(image.Rect(3, 2, 3+w, 2+h)).(*image.RGBA)
		pw, ph := pad16(w), pad16(h)
		want, got := make([]byte, pw*ph*3/2), make([]byte, pw*ph*3/2)
		refToNV12(img, pw, ph, want)
		rgbaToNV12(img, pw, ph, got)
		if !bytes.Equal(got, want) {
			t.Fatalf("%dx%d: toNV12 differs", w, h)
		}
		r.Read(want) // random YUV exercises every clamp
		out := image.NewRGBA(image.Rect(0, 0, w, h))
		nv12Into(out, want, pw, ph)
		if !bytes.Equal(out.Pix, refToRGBA(want, pw, ph, w, h).Pix) {
			t.Fatalf("%dx%d: toRGBA differs", w, h)
		}
	}
}

func BenchmarkToNV12(b *testing.B) {
	img := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	buf := make([]byte, 1920*1088*3/2)
	for b.Loop() {
		rgbaToNV12(img, 1920, 1088, buf)
	}
}

func BenchmarkToRGBA(b *testing.B) {
	out := image.NewRGBA(image.Rect(0, 0, 1920, 1080))
	buf := make([]byte, 1920*1088*3/2)
	for b.Loop() {
		nv12Into(out, buf, 1920, 1088)
	}
}
