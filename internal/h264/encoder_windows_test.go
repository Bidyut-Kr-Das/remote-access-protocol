package h264

import (
	"image"
	"math/rand"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// noise returns frames no encoder can predict, so the rate control alone sets their size.
func noise(w, h, n, amp int) []*image.RGBA {
	r := rand.New(rand.NewSource(3))
	out := make([]*image.RGBA, n)
	for i := range out {
		out[i] = image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y += 4 {
			for x := 0; x < w; x += 4 {
				g := byte(128 - amp + r.Intn(2*amp+1))
				v := []byte{g, g, g, 255}
				for dy := range 4 {
					for dx := range 4 {
						copy(out[i].Pix[(y+dy)*out[i].Stride+4*(x+dx):], v)
					}
				}
			}
		}
	}
	return out
}

// eachBackend runs f on an encoder of each kind this machine has.
func eachBackend(t *testing.T, w, h, fps, kbps int, f func(t *testing.T, e *Encoder)) {
	if !Available() {
		t.Skip("Media Foundation H.264 not available")
	}
	for name, b := range map[string]backend{"software": backendSoftware, "hardware": backendHardware} {
		t.Run(name, func(t *testing.T) {
			e, err := newEncoder(w, h, fps, kbps, b)
			if err != nil {
				if b == backendHardware {
					t.Skip(err)
				}
				t.Fatal(err)
			}
			defer e.Close()
			f(t, e)
			if e.Hardware() != (b == backendHardware) {
				t.Errorf("Hardware() = %v: unexpected fallback", e.Hardware())
			}
		})
	}
}

func encode(t *testing.T, e *Encoder, img *image.RGBA) []byte {
	t.Helper()
	au, err := e.Encode(img)
	if err != nil || len(au) == 0 {
		t.Fatalf("encode: %d bytes, %v", len(au), err)
	}
	return au
}

func wantIDR(t *testing.T, au []byte, at string) {
	t.Helper()
	if !IsKeyFrame(au) || !hasNAL(au, 7) || !hasNAL(au, 8) {
		t.Fatalf("%s: NALs %v, want IDR with SPS/PPS", at, nalTypes(au))
	}
}

func TestSetBitrate(t *testing.T) {
	src := noise(1280, 720, 8, 24)
	eachBackend(t, 1280, 720, 30, 8000, func(t *testing.T, e *Encoder) {
		n := 0
		mean := func(kbps int) float64 {
			if err := e.SetBitrate(kbps); err != nil {
				t.Fatal(err)
			}
			total := 0
			for i := range 45 {
				au := encode(t, e, src[n%len(src)])
				if n > 0 && IsKeyFrame(au) {
					t.Fatalf("frame %d: rate change forced an IDR", n)
				}
				n++
				if i >= 15 { // let the rate control settle
					total += len(au)
				}
			}
			return float64(total) / 30 * 8 * 30 / 1000 // kbps at 30 fps
		}
		high, low, again := mean(8000), mean(1000), mean(6000)
		t.Logf("asked 8000/1000/6000 kbps, got %.0f/%.0f/%.0f", high, low, again)
		if low > high/3 || again < low*3 {
			t.Errorf("size does not follow the bitrate")
		}
		if e.SetBitrate(0) == nil || e.SetBitrate(-1) == nil {
			t.Error("bad bitrate accepted")
		}
	})
}

// Forced and GOP IDRs carry SPS/PPS, and every frame decodes to itself, not to its predecessor.
func TestKeyFramesAndOneInOneOut(t *testing.T) {
	src := noise(320, 240, 4, 100)
	eachBackend(t, 320, 240, 3, 2000, func(t *testing.T, e *Encoder) {
		d, err := NewDecoder()
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		out := new(image.RGBA)
		var buf *byte
		keys := 0
		for i := range 70 { // GOP is 10*fps = 30
			if i == 10 {
				if err := e.ForceKeyFrame(); err != nil {
					t.Fatal(err)
				}
			}
			au := encode(t, e, src[i%4])
			if i == 0 || i == 10 {
				wantIDR(t, au, "first/forced")
			}
			if IsKeyFrame(au) {
				wantIDR(t, au, "GOP")
				keys++
			}
			if ok, err := d.DecodeTo(out, au, 320, 240); !ok || err != nil {
				t.Fatalf("frame %d: ok=%v %v", i, ok, err)
			}
			if i == 0 {
				buf = unsafe.SliceData(out.Pix)
			} else if buf != unsafe.SliceData(out.Pix) {
				t.Fatal("DecodeTo reallocated")
			}
			if cur, prev := meanAbsErr(src[i%4], out)[1], meanAbsErr(src[(i+3)%4], out)[1]; cur*2 > prev {
				t.Fatalf("frame %d: MAE %.1f against its source, %.1f against the previous one", i, cur, prev)
			}
		}
		if keys < 3 {
			t.Errorf("%d key frames, want first, forced and one from the GOP", keys)
		}
	})
}

func TestHardwareFallback(t *testing.T) {
	if !Available() {
		t.Skip("Media Foundation H.264 not available")
	}
	e, err := newEncoder(640, 360, 30, 4000, backendHardware)
	if err != nil {
		t.Skip(err)
	}
	defer e.Close()
	d, err := NewDecoder()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	src := noise(640, 360, 4, 100)
	step := func(i int) []byte {
		au := encode(t, e, src[i%4])
		if img, err := d.Decode(au, 640, 360); err != nil || img == nil || meanAbsErr(src[i%4], img)[1] > 40 {
			t.Fatalf("frame %d: decode across backends failed: %v", i, err)
		}
		return au
	}
	for i := range 5 {
		step(i)
	}
	if err := e.SetBitrate(1500); err != nil {
		t.Fatal(err)
	}
	if err := e.await(&e.haveOut, time.Now()); err == nil { // nothing is pending: the bound must fire
		t.Fatal("await did not time out")
	}
	e.activate.call(shutdownObject) // kill the driver's MFT mid-stream
	wantIDR(t, step(5), "after fallback")
	if e.Hardware() || e.kbps != 1500 {
		t.Fatalf("hardware=%v kbps=%d after fallback", e.Hardware(), e.kbps)
	}
	step(6)
}

func TestSoftwareEnv(t *testing.T) {
	if !Available() {
		t.Skip("Media Foundation H.264 not available")
	}
	t.Setenv("RAP_SOFTWARE_CODEC", "1")
	e, err := NewEncoder(320, 240, 30, 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if e.Hardware() {
		t.Fatal("hardware used despite RAP_SOFTWARE_CODEC=1")
	}
}

func handles() uint32 {
	var n uint32
	windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount").Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&n)))
	return n
}

func threads() (n int) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return 0
	}
	defer windows.CloseHandle(snap)
	te := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}
	for err = windows.Thread32First(snap, &te); err == nil; err = windows.Thread32Next(snap, &te) {
		if te.OwnerProcessID == windows.GetCurrentProcessId() {
			n++
		}
	}
	return n
}

// private returns the committed private bytes of the process.
func private() uintptr {
	var c struct {
		cb, faults uint32
		v          [8]uintptr // v[6] is PagefileUsage
	}
	c.cb = uint32(unsafe.Sizeof(c))
	windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo").Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&c)), uintptr(c.cb))
	return c.v[6]
}

func TestNoLeak(t *testing.T) {
	if !Available() {
		t.Skip("Media Foundation H.264 not available")
	}
	src := noise(640, 360, 2, 100)
	for _, b := range []backend{backendSoftware, backendHardware} {
		cycle := func(n int) {
			for range n {
				e, err := newEncoder(640, 360, 30, 1000, b)
				if err != nil {
					if b == backendHardware {
						t.Skip(err)
					}
					t.Fatal(err)
				}
				d, err := NewDecoder()
				if err != nil {
					t.Fatal(err)
				}
				for _, f := range src {
					if _, err := d.Decode(encode(t, e, f), 640, 360); err != nil {
						t.Fatal(err)
					}
				}
				e.Close()
				d.Close()
			}
		}
		cycle(5)
		time.Sleep(200 * time.Millisecond)
		h0, m0, t0 := handles(), private(), threads()
		cycle(50)
		time.Sleep(200 * time.Millisecond)
		h1, m1, t1 := handles(), private(), threads()
		t.Logf("backend %d: handles %d to %d, private %d to %d MB, threads %d to %d over 50 cycles", b, h0, h1, m0>>20, m1>>20, t0, t1)
		// shortcut: AMD's MFT keeps about 3 handles per instance even after ShutdownObject; encoders are only made on start and resize.
		limit := uint32(50)
		if b == backendHardware {
			limit = 5 * 50
		}
		if h1 > h0+limit || m1 > m0+100<<20 {
			t.Errorf("backend %d leaks", b)
		}
	}
}
