package host

import (
	"image"
	"testing"
	"time"

	"rap/internal/capture"
	"rap/internal/h264"
)

// A short run on this PC's real screen; input and clipboard are faked. It reports, and only fails on errors.
func TestRealScreen(t *testing.T) {
	if testing.Short() || !h264.Available() {
		t.Skip("needs a screen and a codec")
	}
	img, _, err := capture.Grab()
	if err != nil {
		t.Skip("no screen:", err)
	}
	sw, sh := img.Rect.Dx(), img.Rect.Dy()

	h := New(t.Logf)
	h.newClip = noClip
	c := &fakeConn{done: make(chan struct{})}
	time.AfterFunc(5*time.Second, func() { close(c.done) })
	h.Run(c)
	t.Logf("screen %dx%d: %d frames in 5 s as the screen happened to be", sw, sh, c.sent())

	// Every frame treated as changed: what the stages cost and the rate they allow.
	for _, width := range []int{1920, 1280} {
		w, ht := videoSize(sw, sh, width)
		enc, err := h264.NewEncoder(w, ht, 60, 8000)
		if err != nil {
			t.Fatal(err)
		}
		var scaled *image.RGBA
		var grab, fresh, scale, encode time.Duration
		var n, changed int
		for begin := time.Now(); time.Since(begin) < 3*time.Second; n++ {
			t0 := time.Now()
			img, ch, err := capture.Grab()
			if err != nil {
				t.Fatal(err)
			}
			t1 := time.Now()
			pic := capture.Scale(img, w, ht, &scaled)
			t2 := time.Now()
			if _, err := enc.Encode(pic); err != nil {
				t.Fatal(err)
			}
			if ch {
				changed, fresh = changed+1, fresh+t1.Sub(t0)
			} else {
				grab += t1.Sub(t0)
			}
			scale, encode = scale+t2.Sub(t1), encode+time.Since(t2)
		}
		ms := func(d time.Duration, n int) float64 { return d.Seconds() * 1000 / float64(max(n, 1)) }
		t.Logf("%dx%d: %.0f fps; grab changed %.2f ms (%d), unchanged %.3f ms (%d), scale %.2f ms, encode %.2f ms, hardware %v",
			w, ht, float64(n)/3, ms(fresh, changed), changed, ms(grab, n-changed), n-changed, ms(scale, n), ms(encode, n), enc.Hardware())
		enc.Close()
	}
}
