// Package host runs the sharing side of one viewing session: screen and pointer out, input in.
package host

import (
	"fmt"
	"image"
	"runtime"
	"sync"
	"time"

	"rap/internal/capture"
	"rap/internal/clipboard"
	"rap/internal/h264"
	"rap/internal/input"
	"rap/internal/link"
	"rap/internal/protocol"
)

// Conn is what a session needs from link.Conn.
type Conn interface {
	SendFrame(au []byte, d time.Duration) error
	WantKeyFrame() bool
	Kbps() int
	Send(protocol.Msg) error
	RTT() time.Duration
	Silence() time.Duration
	Done() <-chan struct{}
	Err() error
}

type encoder interface {
	Encode(*image.RGBA) ([]byte, error)
	ForceKeyFrame() error
	SetBitrate(kbps int) error
	Hardware() bool
	Close()
}

const (
	silent       = 1500 * time.Millisecond // nothing from the viewer: let go of its keys
	sharpen      = 8                       // frames sent after movement stops, so the picture gets sharp
	pointerEvery = 33 * time.Millisecond
	logEvery     = 2 * time.Second
)

// Host is used for one session.
type Host struct {
	logf func(string, ...any)

	// Replaced in tests.
	grab    func() (*image.RGBA, bool, error)
	encoder func(w, h, fps, kbps int) (encoder, error)
	pointer func() (capture.PointerState, error)
	shape   func(uintptr) (protocol.Cursor, error)
	newClip func() *clipboard.Syncer

	mu      sync.Mutex // guards what follows; input is applied under it, in arrival order
	inj     *input.Injector
	over    bool // Run has ended: input is dropped, or a key could stay down
	moved   image.Point
	movedAt time.Time
	clip    *clipboard.Syncer // only while Run
}

func New(logf func(string, ...any)) *Host {
	w, h, _ := capture.ScreenSize() // zero until the first picture if there is no display now
	return &Host{logf: logf, inj: input.NewInjector(w, h),
		grab:    capture.Grab,
		encoder: newEncoder,
		pointer: capture.Pointer,
		shape:   capture.CursorShape,
		newClip: clipboard.New,
	}
}

func newEncoder(w, h, fps, kbps int) (encoder, error) {
	e, err := h264.NewEncoder(w, h, fps, kbps)
	if err != nil {
		return nil, err
	}
	return e, nil
}

// Handlers is what to hand to link.Accept.
func (h *Host) Handlers() link.Handlers { return link.Handlers{Msg: h.msg} }

func (h *Host) msg(m protocol.Msg) {
	switch m := m.(type) {
	case protocol.MouseMove, protocol.Button, protocol.Wheel, protocol.Key, protocol.Release:
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.over {
			return
		}
		if p, ok := m.(protocol.MouseMove); ok {
			h.moved, h.movedAt = image.Pt(int(p.X), int(p.Y)), time.Now()
		}
		h.inj.Apply(m)
	case protocol.Clipboard:
		h.mu.Lock()
		clip := h.clip
		h.mu.Unlock()
		if clip != nil { // outside the lock: the clipboard can be busy for a while
			clip.Apply(m.Text)
		}
	}
}

func (h *Host) release() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.inj.Release()
}

// Run streams to c until it ends and returns why it did.
func (h *Host) Run(c Conn) error {
	runtime.LockOSThread() // the keep-awake state belongs to the thread
	defer runtime.UnlockOSThread()
	defer keepAwake()()

	clip := h.newClip()
	h.mu.Lock()
	h.clip = clip
	h.mu.Unlock()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		clip.Run(stop, func(text string) { c.Send(protocol.Clipboard{Text: text}) })
	}()
	go func() { // apart from the video, so neither waits for a slow frame
		defer wg.Done()
		h.watch(c, stop)
	}()
	defer func() {
		close(stop)
		h.mu.Lock()
		h.over, h.clip = true, nil
		h.inj.Release()
		h.mu.Unlock()
		wg.Wait()
	}()

	if err := h.stream(c); err != nil {
		return err
	}
	return c.Err()
}

// watch lets go of held input when the viewer goes quiet, and reports the pointer.
func (h *Host) watch(c Conn, stop <-chan struct{}) {
	t := time.NewTicker(pointerEvery)
	defer t.Stop()
	var shape uintptr
	var last capture.PointerState
	var told image.Point // the last position sent
	var toldAt time.Time
	first := true
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		if c.Silence() > silent {
			h.release()
		}
		p, err := h.pointer()
		if err != nil {
			continue // secure desktop
		}
		if p.Visible && p.Shape != shape {
			if cur, err := h.shape(p.Shape); err == nil && c.Send(cur) == nil {
				shape = p.Shape
			}
		}
		at := image.Pt(p.X, p.Y)
		h.mu.Lock()
		// The viewer draws its own moves. Positions are rounded on the way in, hence the slack.
		believed := told // where the viewer thinks the pointer is
		if h.movedAt.After(toldAt) {
			believed = h.moved
		}
		d := at.Sub(believed)
		own := time.Since(h.movedAt) < 250*time.Millisecond || max(d.X, -d.X, d.Y, -d.Y) <= 2
		h.mu.Unlock()
		if first || p.Visible != last.Visible || !own {
			c.Send(protocol.CursorPos{X: uint16(max(p.X, 0)), Y: uint16(max(p.Y, 0)), Visible: p.Visible})
			told, toldAt = at, time.Now()
		}
		last, first = p, false
	}
}

type stats struct {
	since                  time.Time
	frames, grabs, bytes   int
	grabT, scaleT, encodeT time.Duration
}

// video is the state of the stream loop.
type video struct {
	enc              encoder
	w, h, fps        int
	encFPS           int // the rate the encoder was made for
	kbps             int // what the encoder is set to
	tuned            time.Time
	ladder           ladder
	pace             pacer
	work             time.Duration // smoothed scale+encode
	scaled           *image.RGBA
	screen           image.Rectangle
	pending, needKey bool          // a picture the viewer has not had; a keyframe owed
	stale            bool          // scaled does not match the picture
	keyTime          time.Duration // what the last keyframe takes on this link
	lastKey          time.Time
	refine, failures int
	st               stats
}

func (v *video) close() {
	if v.enc != nil {
		v.enc.Close()
		v.enc = nil
	}
}

func (h *Host) stream(c Conn) error {
	v := &video{ladder: newLadder(), fps: 30, st: stats{since: time.Now()}}
	defer v.close()
	timer := time.NewTimer(0)
	defer timer.Stop()
	next := time.Now()
	lost := false
	for {
		select {
		case <-c.Done():
			return nil
		case <-timer.C:
		}
		start := time.Now()
		v.needKey = c.WantKeyFrame() || v.needKey
		link := max(c.Kbps(), 150) // link.MinKbps: the estimator can report less than its own floor
		if !v.pace.busy(start, link) {
			img, changed, err := h.grab()
			v.st.grabs++
			v.st.grabT += time.Since(start)
			switch {
			case err != nil:
				if !lost {
					h.logf("host: no picture: %v", err)
				}
				lost = true
			default:
				lost = false
				if err := h.frame(c, v, img, changed, link); err != nil {
					return err
				}
			}
		}
		h.report(c, v, link)
		// Paced from this capture, with no catching up: a slow stage lowers the rate, never queues.
		// On a steady beat, so timer lateness does not add up, but never catching up.
		if next = next.Add(time.Second / time.Duration(v.fps)); next.Before(time.Now()) {
			next = time.Now()
		}
		timer.Reset(time.Until(next))
	}
}

// frame sends img if the viewer needs it. It returns an error only when the session cannot go on.
func (h *Host) frame(c Conn, v *video, img *image.RGBA, changed bool, link int) error {
	now := time.Now()
	if img.Rect != v.screen {
		v.screen, changed = img.Rect, true
		w, ht := uint16(img.Rect.Dx()), uint16(img.Rect.Dy())
		h.mu.Lock()
		h.inj.W, h.inj.H = w, ht
		h.mu.Unlock()
		c.Send(protocol.Screen{W: w, H: ht})
		v.close()
	}
	if changed {
		v.pending, v.stale, v.refine = true, true, sharpen
	}

	target := encoderKbps(link)
	r := v.ladder.pick(now, link, v.work)
	w, ht := videoSize(v.screen.Dx(), v.screen.Dy(), r.width)
	if v.enc != nil && (w != v.w || ht != v.h) {
		v.close()
	}
	// A new picture size needs a new encoder, which starts with a keyframe.
	fresh := v.enc == nil
	// A request before the last keyframe can have arrived is about that one, and another would only queue.
	keyDue := v.needKey && now.Sub(v.lastKey) > max(c.RTT()+150*time.Millisecond, 500*time.Millisecond, v.keyTime)
	if !fresh && !v.pending && !keyDue && v.refine == 0 {
		return nil
	}
	refps := r.fps != v.fps
	v.fps = r.fps
	if fresh {
		v.encFPS = r.fps
		enc, err := h.encoder(w, ht, r.fps, target)
		if err != nil {
			return h.failed(v, err)
		}
		v.enc, v.w, v.h, v.kbps, v.tuned, v.stale, v.refine = enc, w, ht, target, now, true, sharpen
	} else {
		// The encoder spends bitrate/encFPS on each frame whatever the real rate, so a new frame rate
		// needs no new encoder (and no keyframe), only a bitrate scaled to match.
		want := target * v.encFPS / r.fps
		kbps, ok := retune(v.kbps, want, now.Sub(v.tuned))
		if refps {
			kbps, ok = want, true
		}
		if ok {
			if err := v.enc.SetBitrate(kbps); err != nil {
				v.close()
				return h.failed(v, err)
			}
			v.kbps, v.tuned = kbps, now
		}
	}
	if keyDue && !fresh {
		if err := v.enc.ForceKeyFrame(); err != nil {
			v.close()
			return h.failed(v, err)
		}
	}

	start := time.Now() // after any encoder setup, which is not the cost of a frame
	pic := img
	if w != img.Rect.Dx() || ht != img.Rect.Dy() {
		if v.stale || v.scaled == nil {
			capture.Scale(img, w, ht, &v.scaled)
		}
		pic = v.scaled
	}
	v.stale = false
	t := time.Now()
	v.st.scaleT += t.Sub(start)
	au, err := v.enc.Encode(pic)
	v.st.encodeT += time.Since(t)
	if err != nil {
		v.close()
		return h.failed(v, err)
	}
	v.failures = 0
	if len(au) == 0 {
		return nil // the encoder holds it: pending stays, so it is fed again
	}
	if !fresh { // the first frame at a size is not typical
		v.work = (7*v.work + time.Since(start)) / 8
	}
	if !changed && !v.pending && v.refine > 0 {
		v.refine--
	}
	v.pending = false
	if h264.IsKeyFrame(au) {
		v.needKey, v.lastKey = false, now
		v.keyTime = time.Duration(8*len(au)/link) * time.Millisecond
	}
	v.pace.sent(len(au))
	v.st.frames++
	v.st.bytes += len(au)
	c.SendFrame(au, time.Second/time.Duration(r.fps)) // a dead connection shows on Done
	return nil
}

// failed retries with a new encoder next time, and gives up when that keeps not helping.
func (h *Host) failed(v *video, err error) error {
	v.failures++
	h.logf("host: encoder: %v", err)
	if v.failures >= 10 {
		return fmt.Errorf("host: cannot encode: %w", err)
	}
	time.Sleep(time.Duration(v.failures) * 50 * time.Millisecond)
	return nil
}

func (h *Host) report(c Conn, v *video, link int) {
	s := &v.st
	el := time.Since(s.since)
	if el < logEvery {
		return
	}
	ms := func(d time.Duration, n int) float64 { return float64(d.Microseconds()) / 1000 / float64(max(n, 1)) }
	codec := "none"
	if v.enc != nil {
		codec = "h264-software"
		if v.enc.Hardware() {
			codec = "h264-hardware"
		}
	}
	h.logf("host: %dx%d@%d, %.1f fps sent, link %d kbps, sent %.0f kbps, rtt %v, capture %.1f scale %.1f encode %.1f ms, %s",
		v.w, v.h, v.fps, float64(s.frames)/el.Seconds(), link, float64(8*s.bytes)/1000/el.Seconds(),
		c.RTT().Round(time.Millisecond), ms(s.grabT, s.grabs), ms(s.scaleT, s.frames), ms(s.encodeT, s.frames), codec)
	*s = stats{since: time.Now()}
}
