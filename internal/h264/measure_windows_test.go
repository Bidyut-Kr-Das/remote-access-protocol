package h264

import (
	"image"
	"math/rand"
	"os"
	"slices"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// textured returns frame i of a scrolling desktop-like page: hard edges that move.
func textured(w, h, n int) []*image.RGBA {
	r := rand.New(rand.NewSource(1))
	page := image.NewRGBA(image.Rect(0, 0, w, h+4*n))
	for y := 0; y < page.Rect.Dy(); y += 4 {
		for x := 0; x < w; x += 4 {
			v := uint8(255)
			if y%20 < 12 && r.Intn(3) == 0 {
				v = uint8(r.Intn(120))
			}
			for dy := 0; dy < 4 && y+dy < page.Rect.Dy(); dy++ {
				for dx := 0; dx < 4 && x+dx < w; dx++ {
					copy(page.Pix[(y+dy)*page.Stride+4*(x+dx):], []byte{v, v, v, 255})
				}
			}
		}
	}
	out := make([]*image.RGBA, n)
	for i := range out {
		out[i] = page.SubImage(image.Rect(0, 4*i, w, 4*i+h)).(*image.RGBA)
	}
	return out
}

func cpuTime() time.Duration {
	var c, e, k, u windows.Filetime
	windows.GetProcessTimes(windows.CurrentProcess(), &c, &e, &k, &u)
	ticks := func(f windows.Filetime) int64 { return int64(f.HighDateTime)<<32 | int64(f.LowDateTime) }
	return time.Duration(ticks(k)+ticks(u)) * 100
}

// Run with RAP_MEASURE=1 go test -run Measure -v; it backs the preferHardware choice.
func TestMeasure(t *testing.T) {
	if os.Getenv("RAP_MEASURE") == "" {
		t.Skip("set RAP_MEASURE=1")
	}
	const frames = 90
	for _, c := range []struct {
		w, h  int
		noisy bool // noisy content keeps the rate control busy; scrolling text does not
	}{{1280, 720, false}, {1920, 1080, false}, {1280, 720, true}, {1920, 1080, true}} {
		w, h := c.w, c.h
		src := textured(w, h, frames)
		if c.noisy {
			loop := noise(w, h, 8, 24)
			for i := range src {
				src[i] = loop[i%8]
			}
		}
		buf := make([]byte, pad16(w)*pad16(h)*3/2)
		out := image.NewRGBA(image.Rect(0, 0, w, h))
		t0 := time.Now()
		for _, f := range src {
			rgbaToNV12(f, pad16(w), pad16(h), buf)
		}
		t1 := time.Now()
		for range src {
			nv12Into(out, buf, pad16(w), pad16(h))
		}
		t.Logf("noisy=%v %dx%d convert: toNV12 %.2fms toRGBA %.2fms", c.noisy, w, h, ms(t1.Sub(t0))/frames, ms(time.Since(t1))/frames)
		for _, paced := range []bool{false, true} {
			for _, b := range []backend{backendSoftware, backendHardware} {
				e, err := newEncoder(w, h, 60, 8000, b)
				if err != nil {
					t.Log(err)
					continue
				}
				d, err := NewDecoder()
				if err != nil {
					t.Fatal(err)
				}
				var enc, dec []float64
				var bytes int
				var mae float64
				var cpu time.Duration
				t2 := time.Now()
				if err := e.SetBitrate(8000); err != nil {
					t.Fatal(err)
				}
				set := ms(time.Since(t2))
				for i, f := range src {
					c0, t0 := cpuTime(), time.Now()
					au, err := e.Encode(f)
					x := time.Since(t0)
					cpu += cpuTime() - c0
					if err != nil {
						t.Fatal(err)
					}
					t1 := time.Now()
					ok, err := d.DecodeTo(out, au, w, h)
					y := time.Since(t1)
					if !ok || err != nil {
						t.Fatalf("frame %d: ok=%v %v", i, ok, err)
					}
					if i > 0 {
						enc, dec, bytes = append(enc, ms(x)), append(dec, ms(y)), bytes+len(au)
					}
					if i == frames-1 {
						sub := image.NewRGBA(out.Rect)
						for row := range h {
							copy(sub.Pix[row*sub.Stride:][:4*w], f.Pix[row*f.Stride:])
						}
						mae = meanAbsErr(sub, out)[1]
					}
					if paced {
						time.Sleep(time.Until(t0.Add(time.Second / 60)))
					}
				}
				stat := func(v []float64) (avg, p95 float64) {
					slices.Sort(v)
					for _, x := range v {
						avg += x
					}
					return avg / float64(len(v)), v[len(v)*95/100]
				}
				ea, ep := stat(enc)
				da, dp := stat(dec)
				t.Logf("%dx%d paced=%v hw=%v: encode %.2f (p95 %.2f) decode %.2f (p95 %.2f) ms, CPU/encode %.2fms, %.1f KB/frame, last MAE %.2f, SetBitrate %.2fms, max encode %.2f",
					w, h, paced, e.Hardware(), ea, ep, da, dp, ms(cpu)/frames, float64(bytes)/(frames-1)/1024, mae, set, enc[len(enc)-1])
				e.Close()
				d.Close()
			}
		}
	}
}
