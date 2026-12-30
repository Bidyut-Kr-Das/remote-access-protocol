// Package capture grabs the primary display and reads the pointer.
package capture

import (
	"bytes"
	"encoding/binary"
	"errors"
	"image"
	"log"
	"runtime"
	"sync"
	"time"

	"github.com/kbinani/screenshot"
)

// dims converts bounds to wire dimensions, rejecting empty or >65535 sizes.
func dims(b image.Rectangle) (w, h uint16, err error) {
	if b.Empty() {
		return 0, 0, errors.New("capture: empty bounds (no display?)")
	}
	if b.Dx() > 0xFFFF || b.Dy() > 0xFFFF {
		return 0, 0, errors.New("capture: dimensions exceed 65535")
	}
	return uint16(b.Dx()), uint16(b.Dy()), nil
}

// primary is the index of the display at the desktop origin, the one absolute mouse input maps to.
func primary() int {
	for i := range screenshot.NumActiveDisplays() {
		if screenshot.GetDisplayBounds(i).Min == (image.Point{}) {
			return i
		}
	}
	return 0
}

// ScreenSize returns the primary display size.
func ScreenSize() (w, h uint16, err error) {
	return dims(screenshot.GetDisplayBounds(primary()))
}

// dxgiGrabber is a DXGI desktop duplicator for display 0 (dxgi_windows.go fills it in).
type dxgiGrabber struct {
	rect  image.Rectangle
	frame func(dst *image.RGBA) error // errNoNewFrame when nothing changed since the last call
	close func()
}

func (g *dxgiGrabber) grab(dst *image.RGBA) error { return g.frame(dst) }

var (
	errNoNewFrame     = errors.New("capture: no new DXGI frame")
	errBoundsMismatch = errors.New("capture: DXGI output is not display 0") // permanent: stop retrying
)

const dxgiRetryEvery = 2 * time.Second

// Test seams.
var (
	newDXGIFn = newDXGI
	gdiGrab   = func() (*image.RGBA, error) { return screenshot.CaptureDisplay(primary()) }
	now       = time.Now
)

var (
	dxgiMu         sync.Mutex
	dxgi           *dxgiGrabber
	dxgiBuf        *image.RGBA // holds the last DXGI frame
	dxgiOK         bool        // dxgiBuf holds a frame from the current dxgi
	dxgiRetry      time.Time   // no DXGI init before this
	dxgiNever      bool        // DXGI can never match display 0: GDI for the process
	dxgiFailLogged bool        // init failure already logged since DXGI last worked
	gdiLast        *image.RGBA // the last GDI picture, to tell whether the screen changed
)

// Grab captures the primary display, through DXGI Desktop Duplication when it works and GDI
// otherwise (UAC/secure desktop, lock screen, unsupported GPU), retrying DXGI at most every 2 s.
// changed is false when the picture is the same as at the last call. The result is only valid until
// the next Grab: a DXGI result is the same reused buffer every call.
func Grab() (img *image.RGBA, changed bool, err error) {
	dxgiMu.Lock()
	defer dxgiMu.Unlock()
	if dxgi == nil && !dxgiNever && !now().Before(dxgiRetry) {
		g, err := newDXGIFn()
		if err != nil {
			if errors.Is(err, errBoundsMismatch) {
				dxgiNever = true
				log.Printf("capture: DXGI unusable, using GDI permanently: %v", err)
			} else if !dxgiFailLogged {
				log.Printf("capture: DXGI unavailable, using GDI: %v", err)
			}
			dxgiFailLogged = true
			dxgiRetry = now().Add(dxgiRetryEvery)
		} else {
			dxgiFailLogged = false
			log.Print("capture: using DXGI")
			dxgi, dxgiOK = g, false
			if dxgiBuf == nil || dxgiBuf.Rect != g.rect {
				dxgiBuf = image.NewRGBA(g.rect) // GetImage needs a buffer of the exact output size
			}
		}
	}
	if dxgi != nil {
		switch err := dxgi.grab(dxgiBuf); {
		case err == nil:
			dxgiOK, gdiLast = true, nil
			return dxgiBuf, true, nil
		case errors.Is(err, errNoNewFrame):
			if dxgiOK { // still screen: dxgiBuf already holds the current image
				return dxgiBuf, false, nil
			}
		default:
			log.Printf("capture: DXGI lost, using GDI: %v", err)
			dxgi.close()
			dxgi, dxgiRetry = nil, now().Add(dxgiRetryEvery)
		}
	}
	// shortcut: GDI allocates a picture per call and compares all of it; it only serves the lock screen
	// and PCs where DXGI does not work, so give it a reused DIB if those turn out too slow.
	img, err = gdiGrab()
	if err != nil {
		return nil, false, err
	}
	if gdiLast != nil && gdiLast.Rect == img.Rect && bytes.Equal(gdiLast.Pix, img.Pix) {
		return gdiLast, false, nil
	}
	gdiLast = img
	return img, true, nil
}

// Scale returns img shrunk to w x h into *dst, reallocating dst only when the size changes.
// Returns img itself when it already has that size. It is bilinear in fixed point on several cores,
// because it runs on every frame sent below full size.
func Scale(img *image.RGBA, w, h int, dst **image.RGBA) *image.RGBA {
	sw, sh := img.Rect.Dx(), img.Rect.Dy()
	if sw == w && sh == h {
		return img
	}
	if *dst == nil || (*dst).Rect.Dx() != w || (*dst).Rect.Dy() != h {
		*dst = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	d := *dst
	// at maps a destination pixel's centre to a source pixel and the weight (of 256) of the next one.
	at := func(i, from, to int) (int, int, uint32) {
		p := max((2*i+1)*from*128/to-128, 0)
		n := min(p>>8, from-1)
		return n, min(n+1, from-1), uint32(p & 255)
	}
	type column struct {
		a, b int
		f    uint32
	}
	cols := make([]column, w)
	for x := range cols {
		a, b, f := at(x, sw, w)
		cols[x] = column{4 * a, 4 * b, f}
	}
	// mix blends two pixels, two channels at a time.
	mix := func(p, q, f uint32) uint32 {
		const m = 0x00ff00ff
		lo := ((p&m)*(256-f) + (q&m)*f) >> 8 & m
		hi := ((p>>8&m)*(256-f) + (q>>8&m)*f) & (m << 8)
		return lo | hi
	}
	n := min(runtime.GOMAXPROCS(0), 8)
	var wg sync.WaitGroup
	for band := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			le := binary.LittleEndian
			for y := band * h / n; y < (band+1)*h/n; y++ {
				a, b, fy := at(y, sh, h)
				top, bot := img.Pix[a*img.Stride:][:4*sw], img.Pix[b*img.Stride:][:4*sw]
				out := d.Pix[y*d.Stride:][:4*w]
				for x, c := range cols {
					t := mix(le.Uint32(top[c.a:]), le.Uint32(top[c.b:]), c.f)
					u := mix(le.Uint32(bot[c.a:]), le.Uint32(bot[c.b:]), c.f)
					le.PutUint32(out[4*x:], mix(t, u, fy))
				}
			}
		}()
	}
	wg.Wait()
	return d
}
