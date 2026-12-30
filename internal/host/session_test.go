package host

import (
	"errors"
	"image"
	"os"
	"sync"
	"testing"
	"time"

	"rap/internal/capture"
	"rap/internal/clipboard"
	"rap/internal/input"
	"rap/internal/protocol"
)

var injected struct {
	sync.Mutex
	ev []input.Event
}

// No test may ever type or click on this PC.
func TestMain(m *testing.M) {
	input.Send = func(ev []input.Event) {
		injected.Lock()
		defer injected.Unlock()
		injected.ev = append(injected.ev, ev...)
	}
	input.ScanOf = func(vk uint16) uint16 { return vk }
	os.Exit(m.Run())
}

func events() []input.Event {
	injected.Lock()
	defer injected.Unlock()
	return append([]input.Event(nil), injected.ev...)
}

type fakeConn struct {
	mu      sync.Mutex
	frames  [][]byte
	msgs    []protocol.Msg
	wantKey bool
	silence time.Duration
	done    chan struct{}
}

func (c *fakeConn) SendFrame(au []byte, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.frames = append(c.frames, au)
	return nil
}
func (c *fakeConn) WantKeyFrame() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.wantKey
	c.wantKey = false
	return w
}
func (c *fakeConn) Kbps() int { return 20000 }
func (c *fakeConn) Send(m protocol.Msg) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs = append(c.msgs, m)
	return nil
}
func (c *fakeConn) RTT() time.Duration { return 10 * time.Millisecond }
func (c *fakeConn) Silence() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.silence
}
func (c *fakeConn) Done() <-chan struct{} { return c.done }
func (c *fakeConn) Err() error            { return errEnd }
func (c *fakeConn) sent() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.frames)
}

var errEnd = errors.New("test: over")

type fakeEnc struct{ key bool }

func (e *fakeEnc) Encode(*image.RGBA) ([]byte, error) {
	au := []byte{0, 0, 1, 0x41}
	if e.key {
		au[3], e.key = 0x65, false
	}
	return au, nil
}
func (e *fakeEnc) ForceKeyFrame() error { e.key = true; return nil }
func (e *fakeEnc) SetBitrate(int) error { return nil }
func (e *fakeEnc) Hardware() bool       { return false }
func (e *fakeEnc) Close()               {}

func noClip() *clipboard.Syncer {
	return &clipboard.Syncer{
		Get: func() (string, error) { return "", nil },
		Set: func(string) error { return nil },
		Seq: func() uint32 { return 0 },
	}
}

func until(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out: " + what)
		}
	}
}

func TestSession(t *testing.T) {
	var scr struct {
		sync.Mutex
		img     *image.RGBA
		changed bool
	}
	show := func(w, h int) {
		scr.Lock()
		defer scr.Unlock()
		scr.img, scr.changed = image.NewRGBA(image.Rect(0, 0, w, h)), true
	}
	show(640, 480)
	h := New(t.Logf)
	h.grab = func() (*image.RGBA, bool, error) {
		scr.Lock()
		defer scr.Unlock()
		changed := scr.changed
		scr.changed = false
		return scr.img, changed, nil
	}
	h.encoder = func(int, int, int, int) (encoder, error) { return &fakeEnc{key: true}, nil }
	h.pointer = func() (capture.PointerState, error) {
		return capture.PointerState{Shape: 1, X: 5, Y: 6, Visible: true}, nil
	}
	h.shape = func(uintptr) (protocol.Cursor, error) { return protocol.Cursor{W: 1, H: 1, Pix: make([]byte, 4)}, nil }
	h.newClip = noClip
	c := &fakeConn{done: make(chan struct{})}
	result := make(chan error, 1)
	go func() { result <- h.Run(c) }()

	settle := func() int { // the first picture and its sharpening frames, then nothing
		var n int
		until(t, "a still screen to go quiet", func() bool {
			n = c.sent()
			time.Sleep(200 * time.Millisecond)
			return n > 0 && c.sent() == n
		})
		return n
	}
	n := settle()
	if n != 1+sharpen {
		t.Errorf("%d frames for one picture, want %d", n, 1+sharpen)
	}
	time.Sleep(300 * time.Millisecond)
	if c.sent() != n {
		t.Errorf("still screen sent %d more frames", c.sent()-n)
	}

	c.mu.Lock()
	c.wantKey = true
	c.mu.Unlock()
	until(t, "a keyframe on a still screen", func() bool { return c.sent() > n })
	c.mu.Lock()
	if au := c.frames[n]; au[3] != 0x65 {
		t.Errorf("frame after a keyframe request is not an IDR: %x", au)
	}
	c.mu.Unlock()

	// Held keys are lifted when the viewer goes quiet.
	h.Handlers().Msg(protocol.Key{VK: 'A', Down: true})
	before := len(events())
	c.mu.Lock()
	c.silence = 2 * time.Second
	c.mu.Unlock()
	until(t, "release on silence", func() bool { return len(events()) > before })
	if ev := events(); ev[len(ev)-1].Flags&input.KeyUp == 0 {
		t.Errorf("not a key up: %+v", ev[len(ev)-1])
	}
	c.mu.Lock()
	c.silence = 0
	c.mu.Unlock()

	// Messages only a host sends change nothing.
	before = len(events())
	for _, m := range []protocol.Msg{protocol.Screen{W: 1, H: 1}, protocol.Cursor{}, protocol.CursorPos{}, protocol.Bye{}, protocol.Ping{}, protocol.Pong{}} {
		h.Handlers().Msg(m)
	}
	if len(events()) != before {
		t.Error("a wrong-direction message was applied")
	}

	n = settle()
	show(800, 600)
	until(t, "the new size", func() bool { return c.sent() > n })
	h.Handlers().Msg(protocol.MouseMove{X: 799, Y: 599})
	if ev := events(); ev[len(ev)-1].X != 65535 || ev[len(ev)-1].Y != 65535 {
		t.Errorf("mouse not mapped to the new screen: %+v", ev[len(ev)-1])
	}

	// And when the session ends; nothing is applied after that.
	h.Handlers().Msg(protocol.Button{N: 1, Down: true})
	before = len(events())
	close(c.done)
	if err := <-result; err != errEnd {
		t.Errorf("Run = %v", err)
	}
	if ev := events(); len(ev) != before+1 || ev[len(ev)-1].Flags != input.MouseLUp {
		t.Errorf("button not released at the end: %+v", ev[before:])
	}
	h.Handlers().Msg(protocol.Key{VK: 'B', Down: true})
	if len(events()) != before+1 {
		t.Error("input applied after the session ended")
	}

	var screens []protocol.Screen
	cursors, positions := 0, 0
	for _, m := range c.msgs {
		switch m := m.(type) {
		case protocol.Screen:
			screens = append(screens, m)
		case protocol.Cursor:
			cursors++
		case protocol.CursorPos:
			positions++
		}
	}
	if len(screens) != 2 || screens[0] != (protocol.Screen{W: 640, H: 480}) || screens[1] != (protocol.Screen{W: 800, H: 600}) {
		t.Errorf("screen messages %v", screens)
	}
	if cursors != 1 || positions != 1 {
		t.Errorf("%d cursor shapes and %d positions for a pointer that did not change", cursors, positions)
	}
}
