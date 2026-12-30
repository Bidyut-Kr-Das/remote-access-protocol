// Package h264 encodes RGBA frames to H.264 Annex B and back using the
// Windows Media Foundation MFTs (hardware encoder when present). Other platforms get a stub.
package h264

import (
	"image"
	"runtime"
	"sync"
)

// pad16 rounds n up to a whole macroblock. Encoding at 16-aligned sizes keeps
// SPS cropping out of the stream; the decoder output is cropped in Go instead.
func pad16(n int) int { return (n + 15) &^ 15 }

// rgbaToNV12 writes img into dst as NV12 (BT.601 limited range) of size pw×ph,
// replicating edge pixels into the padding. dst must hold pw*ph*3/2 bytes;
// pw and ph must be even and >= the image size.
func rgbaToNV12(img *image.RGBA, pw, ph int, dst []byte) {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	pix, st := img.Pix, img.Stride
	luma, uv := dst[:pw*ph], dst[pw*ph:]
	// One band unit is a chroma row, i.e. two luma rows.
	bands(ph/2, pw, func(from, to int) {
		for y := from; y < to; y++ {
			r0 := pix[min(2*y, h-1)*st:][:4*w]
			r1 := pix[min(2*y+1, h-1)*st:][:4*w]
			lumaRow(luma[2*y*pw:][:pw], r0)
			lumaRow(luma[(2*y+1)*pw:][:pw], r1)
			d := uv[y*pw:][:pw]
			x := 0
			for ; x < w/2; x++ {
				p, q := r0[8*x:][:8:8], r1[8*x:][:8:8]
				r := int(p[0]) + int(p[4]) + int(q[0]) + int(q[4])
				g := int(p[1]) + int(p[5]) + int(q[1]) + int(q[5])
				b := int(p[2]) + int(p[6]) + int(q[2]) + int(q[6])
				putUV(d[2*x:][:2:2], r, g, b)
			}
			for ; x < pw/2; x++ { // odd width and padding: clamp to the last column
				i0, i1 := 4*min(2*x, w-1), 4*min(2*x+1, w-1)
				r := int(r0[i0]) + int(r0[i1]) + int(r1[i0]) + int(r1[i1])
				g := int(r0[i0+1]) + int(r0[i1+1]) + int(r1[i0+1]) + int(r1[i1+1])
				b := int(r0[i0+2]) + int(r0[i1+2]) + int(r1[i0+2]) + int(r1[i1+2])
				putUV(d[2*x:][:2:2], r, g, b)
			}
		}
	})
}

func lumaRow(d, row []byte) {
	w := len(row) / 4
	for x := range d[:w] {
		p := row[4*x:][:3:3]
		d[x] = uint8((66*int(p[0])+129*int(p[1])+25*int(p[2])+128)>>8 + 16)
	}
	for x := w; x < len(d); x++ {
		d[x] = d[w-1]
	}
}

// putUV takes sums of 4 pixels, hence the shift by 10 instead of 8.
func putUV(d []byte, r, g, b int) {
	d[0] = uint8((-38*r-74*g+112*b+512)>>10 + 128)
	d[1] = uint8((112*r-94*g-18*b+512)>>10 + 128)
}

// nv12Into converts the top-left of an NV12 buffer into img (its size decides
// the crop). The Y plane is stride bytes wide and rows lines tall, UV follows
// at stride*rows. The caller checks that src is large enough.
func nv12Into(img *image.RGBA, src []byte, stride, rows int) {
	w, h := img.Rect.Dx(), img.Rect.Dy()
	uv := src[stride*rows:]
	bands(h, w, func(from, to int) {
		for y := from; y < to; y++ {
			ys := src[y*stride:][:w]
			us := uv[(y/2)*stride:][:w+w&1]
			d := img.Pix[y*img.Stride:][:4*w]
			x := 0
			for ; x+1 < w; x += 2 { // a pixel pair shares one chroma sample
				u, v := int(us[x])-128, int(us[x+1])-128
				rc, gc, bc := 409*v+128, -100*u-208*v+128, 516*u+128
				p := d[4*x:][:8:8]
				c0, c1 := 298*(int(ys[x])-16), 298*(int(ys[x+1])-16)
				p[0], p[1], p[2], p[3] = clip((c0+rc)>>8), clip((c0+gc)>>8), clip((c0+bc)>>8), 255
				p[4], p[5], p[6], p[7] = clip((c1+rc)>>8), clip((c1+gc)>>8), clip((c1+bc)>>8), 255
			}
			if x < w {
				u, v := int(us[x])-128, int(us[x+1])-128
				c := 298 * (int(ys[x]) - 16)
				p := d[4*x:][:4:4]
				p[0], p[1], p[2], p[3] = clip((c+409*v+128)>>8), clip((c-100*u-208*v+128)>>8), clip((c+516*u+128)>>8), 255
			}
		}
	})
}

// bands splits n rows of the given width over a few goroutines.
func bands(n, width int, fn func(from, to int)) {
	k := min(runtime.GOMAXPROCS(0), 4)
	if n*width < 1<<15 || k < 2 {
		fn(0, n)
		return
	}
	var wg sync.WaitGroup
	for i := 1; i < k; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn(i*n/k, (i+1)*n/k)
		}()
	}
	fn(0, n/k)
	wg.Wait()
}

// clipTable covers every value the YUV formulas can reach (about -280..540).
var clipTable = func() (t [1024]uint8) {
	for i := range t {
		t[i] = uint8(min(max(i-384, 0), 255))
	}
	return
}()

func clip(v int) uint8 { return clipTable[(v+384)&1023] }
