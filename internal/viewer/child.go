package viewer

import (
	"bufio"
	"bytes"
	_ "embed"
	"image"
	"image/color"
	"io"
	"log"
	"math"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/text/v2"
	"github.com/hajimehoshi/ebiten/v2/vector"

	"rap/internal/clipboard"
	"rap/internal/h264"
	"rap/internal/protocol"
	"rap/internal/view"
)

// IBM Plex Sans, SIL Open Font License: font/LICENSE.txt.
//
//go:embed font/IBMPlexSans-Medium.ttf
var fontTTF []byte

const (
	fadeTime   = 200 * time.Millisecond
	remoteIdle = 500 * time.Millisecond // after this, a pointer that is elsewhere was moved over there
)

var (
	background = color.NRGBA{0x1b, 0x1d, 0x21, 255}
	panel      = color.NRGBA{0x25, 0x28, 0x2e, 255}
	textColor  = color.NRGBA{0xf1, 0xf2, 0xf4, 255}
	muted      = color.NRGBA{0xb0, 0xb5, 0xbf, 255}
	accent     = color.NRGBA{0x5c, 0xc8, 0xe0, 255}
)

// Seams for the dev-only window test.
var (
	testDrawn   func(screen *ebiten.Image, shown int)
	testDecoded func(took time.Duration)
	testStart   func(*child)
)

type child struct {
	in   *input
	clip *clipboard.Syncer

	outMu  sync.Mutex
	out    []protocol.Msg
	outKF  bool
	outNew chan struct{}

	// picMu guards the decoded picture only: the window thread never takes it.
	picMu sync.Mutex
	front *image.RGBA
	fresh bool
	count int // pictures decoded

	// mu guards the rest, and is never held across a call into Ebiten.
	mu           sync.Mutex
	sw, sh       int // the host's screen
	vw, vh       int // the video
	ww, wh       int // our window, in pixels
	up           bool
	focused      bool
	blurred      time.Time // when it lost the focus
	minimised    bool
	mouseX       int
	mouseY       int
	mouseIn      bool // the pointer is in the client area
	movedAt      time.Time
	cur          *protocol.Cursor
	curNew       bool
	pos          protocol.CursorPos
	posKnown     bool
	remote       bool // the other PC moved its own pointer
	dirty        bool
	needFit      bool
	quit         atomic.Bool
	fullscreen   atomic.Bool // F11 was pressed
	lastKeyAsked time.Time   // decode goroutine only

	// Game loop only.
	ready   bool
	img     *ebiten.Image
	sprite  *ebiten.Image
	scale   float64
	fade    float64
	tick    time.Time
	motion  bool
	asleep  bool
	font    *text.GoTextFaceSource
	spinFor time.Time
}

// Main is the viewer process. It talks to the parent over r and w, and returns when the window is
// closed or the parent is gone.
func Main(r io.Reader, w io.Writer) error {
	br := bufio.NewReaderSize(r, 64<<10)
	kind, id, err := readFrame(br, downLimit)
	if err == io.EOF {
		return nil
	}
	if err != nil {
		return err
	}
	if kind != kindID {
		return errPipe
	}
	font, err := text.NewGoTextFaceSource(bytes.NewReader(fontTTF))
	if err != nil {
		return err
	}
	c := &child{up: true, clip: clipboard.New(), outNew: make(chan struct{}, 1), front: &image.RGBA{},
		motion: animationsEnabled(), dirty: true, font: font, spinFor: time.Now()}
	c.in = newInput(c.emit)

	stop, written := make(chan struct{}), make(chan struct{})
	go func() { defer close(written); c.write(w, stop) }()
	// Only while this window is in use: the other PC has no business with what is copied meanwhile.
	c.clip.On = func() bool { return c.inUse(0) }
	go c.clip.Run(stop, func(s string) { c.emit(protocol.Clipboard{Text: s}) })
	aus := make(chan []byte, 1)
	go c.decode(aus)
	go func() {
		err := c.read(br, aus)
		if err != io.EOF {
			log.Printf("viewer: %v", err)
		}
		c.quit.Store(true)
		ebiten.ScheduleFrame()
		time.Sleep(time.Second)
		os.Exit(0) // the parent is gone and the window did not close: do not linger
	}()
	if testStart != nil {
		testStart(c)
	}

	ebiten.SetWindowTitle(groupID(string(id)))
	ebiten.SetWindowSize(960, 540)
	ebiten.SetWindowResizingMode(ebiten.WindowResizingModeEnabled)
	ebiten.SetScreenClearedEveryFrame(false)
	ebiten.SetRunnableOnUnfocused(true)
	err = ebiten.RunGame(c)

	closeWindow()
	c.in.SetActive(false)
	close(stop)
	select {
	case <-written:
	case <-time.After(500 * time.Millisecond):
	}
	return err
}

func groupID(id string) string {
	if len(id) != 9 {
		return id
	}
	return id[:3] + " " + id[3:6] + " " + id[6:]
}

func (c *child) emit(m protocol.Msg) {
	c.outMu.Lock()
	c.out = append(c.out, m)
	c.outMu.Unlock()
	signal(c.outNew)
}

func (c *child) askKeyFrame() {
	if time.Since(c.lastKeyAsked) < 500*time.Millisecond {
		return
	}
	c.lastKeyAsked = time.Now()
	c.outMu.Lock()
	c.outKF = true
	c.outMu.Unlock()
	signal(c.outNew)
}

// write is the only writer of the pipe. On stop it sends what is left, the final Release included.
func (c *child) write(w io.Writer, stop <-chan struct{}) {
	for last := false; !last; {
		select {
		case <-c.outNew:
		case <-stop:
			last = true
		}
		c.outMu.Lock()
		out, kf := c.out, c.outKF
		c.out, c.outKF = nil, false
		c.outMu.Unlock()
		if kf && writeFrame(w, kindKeyFrame, nil) != nil {
			return
		}
		for _, m := range out {
			if writeFrame(w, kindMsg, protocol.Marshal(m)) != nil {
				return
			}
		}
	}
}

// inUse is whether the window is connected and has the focus, or had it within grace.
func (c *child) inUse(grace time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.up && (c.focused || time.Since(c.blurred) < grace)
}

func (c *child) read(r io.Reader, aus chan<- []byte) error {
	for {
		kind, p, err := readFrame(r, downLimit)
		if err != nil {
			return err
		}
		switch kind {
		case kindAU:
			aus <- p // in order: every frame builds on the one before
			continue
		case kindConnected:
			c.setConnected(len(p) == 1 && p[0] == 1)
		case kindDelay:
			continue // nothing in this window shows it
		case kindMsg:
			m, err := protocol.Unmarshal(p)
			if err != nil {
				return err
			}
			c.message(m)
		default:
			return errPipe
		}
		ebiten.ScheduleFrame()
	}
}

func (c *child) setConnected(up bool) {
	c.mu.Lock()
	c.up, c.dirty = up, true
	c.mu.Unlock()
	c.updateActive()
	refreshCursor()
}

func (c *child) message(m protocol.Msg) {
	if clip, ok := m.(protocol.Clipboard); ok {
		if c.inUse(2 * time.Second) { // copied there just before switching windows
			c.clip.Apply(clip.Text)
		}
		return
	}
	c.mu.Lock()
	switch m := m.(type) {
	case protocol.Screen:
		if m.W > 0 && m.H > 0 && m.W <= 16384 && m.H <= 16384 {
			c.needFit = c.needFit || int(m.W) != c.sw || int(m.H) != c.sh
			c.sw, c.sh, c.dirty = int(m.W), int(m.H), true
		}
	case protocol.Cursor:
		c.cur, c.curNew, c.dirty = &m, true, true
	case protocol.CursorPos:
		c.cursorPos(m)
	}
	c.mu.Unlock()
	refreshCursor()
}

// cursorPos tells the host's echo of our own movement from movement over there. c.mu is held.
func (c *child) cursorPos(m protocol.CursorPos) {
	moved := m != c.pos
	c.pos, c.posKnown = m, true
	x, y, inside := view.Map(c.mouseX, c.mouseY, c.picture(), c.sw, c.sh)
	over := c.mouseIn && inside
	far := abs(int(x)-int(m.X)) > 4 || abs(int(y)-int(m.Y)) > 4
	if moved && over && far && time.Since(c.movedAt) > remoteIdle {
		c.remote = true
	}
	if moved && (!over || c.remote) {
		c.dirty = true
	}
}

func abs(v int) int { return max(v, -v) }

// picture is where the video is in the window. It takes the screen's shape, which a scaled-down video
// only has to within a block. c.mu is held.
func (c *child) picture() image.Rectangle {
	switch {
	case c.vw == 0:
		return image.Rectangle{}
	case c.sw == 0:
		return view.Place(c.vw, c.vh, c.ww, c.wh)
	}
	return view.Place(c.sw, c.sh, c.ww, c.wh)
}

// decode runs apart from the window so a slow draw never delays it. Every frame is decoded; the window
// uploads only the newest.
func (c *child) decode(aus <-chan []byte) {
	var dec *h264.Decoder
	var cw, ch int
	back := &image.RGBA{}
	for au := range aus {
		key := h264.IsKeyFrame(au)
		if key {
			if w, h, ok := codedSize(au); ok {
				cw, ch = w, h
			}
		}
		if dec == nil {
			if !key || cw == 0 {
				c.askKeyFrame()
				continue
			}
			var err error
			if dec, err = h264.NewDecoder(); err != nil {
				log.Printf("viewer: %v", err)
				c.askKeyFrame()
				continue
			}
		}
		c.mu.Lock()
		w, h := videoSize(c.sw, c.sh, cw, ch)
		c.mu.Unlock()
		start := time.Now()
		ok, err := dec.DecodeTo(back, au, w, h)
		if err != nil {
			log.Printf("viewer: %v", err)
			dec.Close()
			dec = nil
			c.askKeyFrame()
			continue
		}
		if !ok {
			continue
		}
		if testDecoded != nil {
			testDecoded(time.Since(start))
		}
		c.picMu.Lock()
		c.front, back = back, c.front
		c.fresh = true
		c.count++
		c.picMu.Unlock()
		c.mu.Lock()
		resized := w != c.vw || h != c.vh
		c.vw, c.vh, c.dirty = w, h, true
		c.mu.Unlock()
		if resized {
			refreshCursor()
		}
		ebiten.ScheduleFrame()
	}
}

// Window events, from the window thread.

func (c *child) updateActive() {
	c.mu.Lock()
	on := c.focused && c.up && !c.minimised
	c.mu.Unlock()
	c.in.SetActive(on)
	hook(on) // nothing to send the keys to means Windows keeps them
}

// toggleFullscreen only leaves a note: Ebiten's calls wait for the window thread, which the keyboard
// hook must never do.
func (c *child) toggleFullscreen() {
	c.fullscreen.Store(true)
	ebiten.ScheduleFrame()
}

func (c *child) focus(on bool) {
	c.mu.Lock()
	if c.focused && !on {
		c.blurred = time.Now()
	}
	c.focused = on
	c.mu.Unlock()
	c.updateActive()
}

func (c *child) minimise(on bool) {
	c.mu.Lock()
	c.minimised = on
	c.dirty = true
	c.mu.Unlock()
	c.updateActive()
}

// at records the pointer and returns where that is on the host's screen.
func (c *child) at(px, py int) (x, y uint16, inside bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return view.Map(px, py, c.picture(), c.sw, c.sh)
}

func (c *child) mouseMove(px, py int) {
	c.mu.Lock()
	if c.mouseIn && px == c.mouseX && py == c.mouseY {
		c.mu.Unlock()
		return // Windows repeats moves that did not move
	}
	// The host's pointer is drawn while ours is elsewhere or the other PC is moving it.
	drawn := c.remote || !c.mouseIn || !image.Pt(c.mouseX, c.mouseY).In(c.picture())
	c.mouseX, c.mouseY, c.mouseIn, c.movedAt = px, py, true, time.Now()
	c.remote = false
	x, y, inside := view.Map(px, py, c.picture(), c.sw, c.sh)
	wake := drawn == inside
	c.dirty = c.dirty || wake
	if inside && c.focused && c.up {
		c.pos.X, c.pos.Y = x, y // the host does not echo our own movement
	}
	c.mu.Unlock()
	if inside || c.in.Held() {
		c.in.Move(x, y)
	}
	if wake {
		ebiten.ScheduleFrame()
	}
}

func (c *child) mouseLeave() {
	c.mu.Lock()
	c.mouseIn, c.dirty = false, true
	c.mu.Unlock()
	ebiten.ScheduleFrame()
}

func (c *child) button(n byte, down bool, px, py int) {
	x, y, inside := c.at(px, py)
	if down && !inside {
		return
	}
	c.in.Button(n, down, x, y)
}

func (c *child) wheel(dx, dy int16, px, py int) {
	if x, y, inside := c.at(px, py); inside {
		c.in.Wheel(dx, dy, x, y)
	}
}

// pointer is what the system pointer should look like here: the host's picture, nothing, or the usual
// arrow. k is the size of one host pixel in ours.
func (c *child) pointer() (cur *protocol.Cursor, k float64, hide, usual bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r := c.picture()
	if !c.up || c.sw == 0 || !image.Pt(c.mouseX, c.mouseY).In(r) || c.cur == nil {
		return nil, 0, false, true
	}
	if c.remote || c.posKnown && !c.pos.Visible {
		return nil, 0, true, false
	}
	return c.cur, cursorScale(r, c.sw), false, false
}

// A shrunk picture must not shrink the pointer past seeing it.
func cursorScale(picture image.Rectangle, screenW int) float64 {
	return min(max(float64(picture.Dx())/float64(screenW), 0.75), 4)
}

// The game loop.

func (c *child) Layout(int, int) (int, int) { panic("unused") }

func (c *child) LayoutF(w, h float64) (float64, float64) {
	s := ebiten.Monitor().DeviceScaleFactor()
	pw, ph := int(math.Round(w*s)), int(math.Round(h*s))
	c.scale = s
	c.mu.Lock()
	changed := pw != c.ww || ph != c.wh
	if changed {
		c.ww, c.wh, c.dirty = pw, ph, true
	}
	c.mu.Unlock()
	if changed {
		refreshCursor()
	}
	return float64(pw), float64(ph)
}

func (c *child) Update() error {
	if c.quit.Load() {
		return ebiten.Termination
	}
	if !c.ready {
		c.ready = true
		setupWindow(c)
	}
	if c.fullscreen.Swap(false) {
		ebiten.SetFullscreen(!ebiten.IsFullscreen())
	}
	now := time.Now()
	dt := min(now.Sub(c.tick), 50*time.Millisecond)
	c.tick = now

	c.mu.Lock()
	target := 0.0
	if !c.up {
		target = 1
	}
	waiting := c.vw == 0
	fit := c.needFit && c.sw > 0
	sw, sh := c.sw, c.sh
	if fit {
		c.needFit = false
	}
	fading := c.fade != target
	if fading {
		step := float64(dt) / float64(fadeTime)
		if !c.motion {
			step = 1
		}
		c.fade = min(max(c.fade+math.Copysign(step, target-c.fade), 0), 1)
	}
	animating := !c.minimised && (fading || c.motion && (waiting || !c.up))
	if animating {
		c.dirty = true
	}
	c.mu.Unlock()

	if fit && !ebiten.IsFullscreen() && !ebiten.IsWindowMaximized() {
		fitWindow(sw, sh)
	}
	// With nothing moving the loop sleeps until something calls ScheduleFrame.
	if asleep := !animating; asleep != c.asleep {
		c.asleep = asleep
		mode := ebiten.FPSModeVsyncOn
		if asleep {
			mode = ebiten.FPSModeVsyncOffMinimum
		}
		//lint:ignore SA1019 the only mode that stops the loop from waking 60 times a second
		ebiten.SetFPSMode(mode)
	}
	return nil
}

func (c *child) Draw(screen *ebiten.Image) {
	c.mu.Lock()
	dirty := c.dirty
	c.dirty = false
	r, sw, sh := c.picture(), c.sw, c.sh
	var cur *protocol.Cursor
	if c.curNew {
		cur, c.curNew = c.cur, false
	}
	pos, over := c.pos, c.mouseIn && image.Pt(c.mouseX, c.mouseY).In(r)
	remote, up := c.remote, c.up
	var hotX, hotY int
	if c.cur != nil {
		hotX, hotY = int(c.cur.HotX), int(c.cur.HotY)
	}
	c.mu.Unlock()

	if cur != nil {
		if c.sprite != nil {
			c.sprite.Deallocate()
		}
		c.sprite = ebiten.NewImage(int(cur.W), int(cur.H))
		c.sprite.WritePixels(cur.Pix)
	}
	// Leaving the screen untouched lets Ebiten skip the present.
	if !dirty {
		return
	}
	c.picMu.Lock()
	if c.fresh {
		c.fresh = false
		if c.img == nil || c.img.Bounds() != c.front.Rect {
			if c.img != nil {
				c.img.Deallocate()
			}
			c.img = ebiten.NewImage(c.front.Rect.Dx(), c.front.Rect.Dy())
		}
		c.img.WritePixels(c.front.Pix)
	}
	shown := c.count
	c.picMu.Unlock()

	screen.Fill(background)
	if c.img == nil {
		c.drawStarting(screen)
	} else {
		b := c.img.Bounds()
		op := &ebiten.DrawImageOptions{}
		if b.Size() != r.Size() { // at exactly 1:1 the default, nearest, keeps every pixel
			op.Filter = ebiten.FilterLinear
		}
		op.GeoM.Scale(float64(r.Dx())/float64(b.Dx()), float64(r.Dy())/float64(b.Dy()))
		op.GeoM.Translate(float64(r.Min.X), float64(r.Min.Y))
		screen.DrawImage(c.img, op)
	}
	if up && c.sprite != nil && pos.Visible && (!over || remote) && c.img != nil && sw > 0 && sh > 0 {
		k := cursorScale(r, sw)
		op := &ebiten.DrawImageOptions{Filter: ebiten.FilterLinear}
		op.GeoM.Translate(float64(-hotX), float64(-hotY))
		op.GeoM.Scale(k, k)
		op.GeoM.Translate(float64(r.Min.X)+float64(int(pos.X)*r.Dx())/float64(sw), float64(r.Min.Y)+float64(int(pos.Y)*r.Dy())/float64(sh))
		screen.DrawImage(c.sprite, op)
	}
	if c.fade > 0 {
		c.drawReconnecting(screen)
	}
	if testDrawn != nil {
		testDrawn(screen, shown)
	}
}

func alpha(c color.NRGBA, a float64) color.NRGBA {
	c.A = uint8(float64(c.A)*a + .5)
	return c
}

func (c *child) spinner(screen *ebiten.Image, x, y, radius, a float64) {
	turn := 0.0
	if c.motion {
		turn = time.Since(c.spinFor).Seconds() * 2 * math.Pi
	}
	var p vector.Path
	p.Arc(float32(x), float32(y), float32(radius), float32(turn), float32(turn+4.2), vector.Clockwise)
	op := &vector.DrawPathOptions{AntiAlias: true}
	op.ColorScale.ScaleWithColor(alpha(accent, a))
	vector.StrokePath(screen, &p, &vector.StrokeOptions{Width: float32(2 * c.scale), LineCap: vector.LineCapRound}, op)
}

func (c *child) label(screen *ebiten.Image, s string, x, y, size float64, clr color.NRGBA) float64 {
	f := &text.GoTextFace{Source: c.font, Size: size * c.scale}
	w := text.Advance(s, f)
	op := &text.DrawOptions{}
	op.SecondaryAlign = text.AlignCenter
	op.GeoM.Translate(math.Round(x), math.Round(y))
	op.ColorScale.ScaleWithColor(clr)
	text.Draw(screen, s, f, op)
	return w
}

// row draws a spinner and a line of text, centred, optionally on a panel.
func (c *child) row(screen *ebiten.Image, s string, clr color.NRGBA, backed bool, a float64) {
	k := c.scale
	f := &text.GoTextFace{Source: c.font, Size: 14 * k}
	w := 28*k + text.Advance(s, f)
	b := screen.Bounds()
	x, y := (float64(b.Dx())-w)/2, float64(b.Dy())/2
	if backed {
		px, py, pw, ph, d := float32(x-20*k), float32(y-24*k), float32(w+40*k), float32(48*k), float32(10*k)
		var p vector.Path
		p.MoveTo(px+d, py)
		p.ArcTo(px+pw, py, px+pw, py+ph, d)
		p.ArcTo(px+pw, py+ph, px, py+ph, d)
		p.ArcTo(px, py+ph, px, py, d)
		p.ArcTo(px, py, px+pw, py, d)
		p.Close()
		op := &vector.DrawPathOptions{AntiAlias: true}
		op.ColorScale.ScaleWithColor(alpha(panel, a))
		vector.FillPath(screen, &p, nil, op)
	}
	c.spinner(screen, x+8*k, y, 7*k, a)
	c.label(screen, s, x+28*k, y, 14, alpha(clr, a))
}

func (c *child) drawStarting(screen *ebiten.Image) {
	if c.fade == 0 {
		c.row(screen, "Starting the screen", muted, false, 1)
	}
}

func (c *child) drawReconnecting(screen *ebiten.Image) {
	b := screen.Bounds()
	vector.FillRect(screen, 0, 0, float32(b.Dx()), float32(b.Dy()), color.NRGBA{0, 0, 0, uint8(140 * c.fade)}, false)
	c.row(screen, "Reconnecting", textColor, true, c.fade)
}
