// Package ui is RAP's control panel window.
package ui

import (
	"reflect"
	"slices"
	"sync/atomic"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
	"github.com/hajimehoshi/ebiten/v2/inpututil"
)

type TSState int

const (
	TSStarting TSState = iota
	TSSignedOut
	TSSigningIn
	TSConnected
	TSOffline
)

type Phase int

const (
	Idle Phase = iota
	Finding
	Checking
	Starting
	Failed
)

type Fault int

const (
	NoFault Fault = iota
	WrongPassword
	PCOffline
	PCBusy
	TooManyTries
	ConnectFailed
)

// Saved is a remembered PC. ID is 9 digits, no spaces.
type Saved struct{ ID, Name string }

// Peer is someone viewing this PC. ID may be empty.
type Peer struct {
	ID, Name string
	Since    time.Time
	Delay    time.Duration
}

type State struct {
	ID, Password string
	Sharing      bool
	TS           TSState
	Account      string
	Peer         *Peer
	Phase        Phase
	Target       string
	Fault        Fault
	Saved        []Saved
}

// Actions are called from the game loop and must not block.
type Actions struct {
	NewPassword func()
	SetSharing  func(on bool)
	Kick        func()
	Connect     func(id, password string)
	Cancel      func()
	SignIn      func()
	SignOut     func()
	Rename      func(id, name string)
	Remove      func(id string)
	Copy        func(text string)
}

const (
	width  = 880
	height = 506
	title  = "RAP"
)

var hidden, quit atomic.Bool

// Show brings the window back. Safe from any goroutine.
func Show() {
	hidden.Store(false)
	showWindow(true)
	ebiten.ScheduleFrame()
}

// Hide removes the window from the screen and taskbar. Safe from any goroutine.
func Hide() {
	hidden.Store(true)
	showWindow(false)
}

// Quit makes Run return. Safe from any goroutine.
func Quit() {
	quit.Store(true)
	ebiten.ScheduleFrame()
}

// Run opens the window and blocks on the main goroutine until Quit.
func Run(state func() State, act Actions) error {
	g := &game{app: newApp(act), state: state}
	g.app.paste = readClipboard
	g.app.motion = animationsEnabled()
	ebiten.SetWindowSize(width, height)
	ebiten.SetWindowTitle(title)
	ebiten.SetWindowClosingHandled(true)
	ebiten.SetScreenClearedEveryFrame(false)
	ebiten.SetRunnableOnUnfocused(true)
	return ebiten.RunGame(g)
}

type game struct {
	app            *app
	state          func() State
	ready, asleep  bool
	wasHidden      bool
	dirty          bool
	scale          float64
	mouseX, mouseY float64
	chars          []rune
	cursor         ebiten.CursorShapeType
	timer          *time.Timer // wakes a sleeping loop to look at state again
	awakeUntil     time.Time
}

// sleep blocks the loop in the OS event wait, so that idling costs next to nothing.
// Input wakes it at once.
func (g *game) sleep(on bool) {
	if on == g.asleep {
		return
	}
	g.asleep = on
	if !on {
		g.timer.Stop()
	}
	mode := ebiten.FPSModeVsyncOn
	if on {
		mode = ebiten.FPSModeVsyncOffMinimum
	}
	//lint:ignore SA1019 the only mode that stops the loop from waking 60 times a second
	ebiten.SetFPSMode(mode)
}

func (g *game) Update() error {
	if quit.Load() {
		return ebiten.Termination
	}
	if !g.ready {
		g.ready = true
		g.timer = time.AfterFunc(time.Hour, ebiten.ScheduleFrame)
		initWindow()
		if hidden.Load() {
			showWindow(false)
		}
	}
	if ebiten.IsWindowBeingClosed() {
		g.app.commitName()
		Hide()
	}
	if hidden.Load() || ebiten.IsWindowMinimized() {
		g.wasHidden = true
		g.sleep(true)
		g.timer.Stop()
		return nil
	}

	a := g.app
	in := g.readInput()
	st := g.state()
	now := time.Now()
	changed := g.wasHidden || !reflect.DeepEqual(st, a.st)
	g.wasHidden = false
	busy := in.pressed || in.released || len(in.chars) > 0 || len(in.keys) > 0 ||
		in.x != g.mouseX || in.y != g.mouseY || a.focused != in.focused
	g.mouseX, g.mouseY = in.x, in.y
	// Follow-on changes to a click arrive shortly after it.
	if busy || changed {
		g.awakeUntil = now.Add(300 * time.Millisecond)
	}
	// A held key or button must be seen every tick, to repeat and to be released.
	held := in.down || len(inpututil.AppendPressedKeys(nil)) > 0
	defer g.rest(now, held)
	if !changed && !busy && !a.busy && (a.wakeAt.IsZero() || now.Before(a.wakeAt)) {
		return nil
	}
	if changed {
		// The caller may reuse the slice and the Peer, so keep a copy to compare with.
		st.Saved = slices.Clone(st.Saved)
		if st.Peer != nil {
			p := *st.Peer
			st.Peer = &p
		}
	} else {
		// Keep the copy: holding the caller's memory would hide changes made in place.
		st = a.st
	}
	a.update(st, in, now)
	shape := ebiten.CursorShapeDefault
	switch {
	case a.hoverText:
		shape = ebiten.CursorShapeText
	case a.hover != "":
		shape = ebiten.CursorShapePointer
	}
	if shape != g.cursor {
		g.cursor = shape
		ebiten.SetCursorShape(shape)
	}
	g.dirty = true
	return nil
}

// rest decides how soon the loop has to run again.
func (g *game) rest(now time.Time, held bool) {
	a := g.app
	if a.busy || held || now.Before(g.awakeUntil) {
		g.sleep(false)
		return
	}
	g.sleep(true)
	next := 200 * time.Millisecond
	if !a.focused {
		next = 500 * time.Millisecond
	}
	if !a.wakeAt.IsZero() {
		next = min(next, max(a.wakeAt.Sub(now), 0))
	}
	g.timer.Reset(next)
}

func (g *game) readInput() input {
	cx, cy := ebiten.CursorPosition()
	s := max(g.scale, 1)
	g.chars = ebiten.AppendInputChars(g.chars[:0])
	in := input{
		x: float64(cx) / s, y: float64(cy) / s,
		down:     ebiten.IsMouseButtonPressed(ebiten.MouseButtonLeft),
		pressed:  inpututil.IsMouseButtonJustPressed(ebiten.MouseButtonLeft),
		released: inpututil.IsMouseButtonJustReleased(ebiten.MouseButtonLeft),
		chars:    g.chars,
		shift:    ebiten.IsKeyPressed(ebiten.KeyShift),
		ctrl:     ebiten.IsKeyPressed(ebiten.KeyControl),
		focused:  ebiten.IsFocused(),
	}
	for _, k := range []ebiten.Key{
		ebiten.KeyTab, ebiten.KeyEnter, ebiten.KeyNumpadEnter, ebiten.KeySpace, ebiten.KeyEscape,
		ebiten.KeyBackspace, ebiten.KeyDelete, ebiten.KeyHome, ebiten.KeyEnd,
		ebiten.KeyArrowLeft, ebiten.KeyArrowRight, ebiten.KeyA, ebiten.KeyV,
	} {
		// Held keys repeat after half a second, like any text box.
		if d := inpututil.KeyPressDuration(k); d == 1 || d > 30 && d%3 == 0 {
			in.keys = append(in.keys, k)
		}
	}
	return in
}

func (g *game) Draw(screen *ebiten.Image) {
	// Leaving the screen untouched lets Ebiten skip the present.
	if !g.dirty {
		return
	}
	g.dirty = false
	g.app.layout(&canvas{dst: screen, s: g.scale, alpha: 1})
}

func (g *game) Layout(w, h int) (int, int) { panic("unused") }

func (g *game) LayoutF(w, h float64) (float64, float64) {
	if s := ebiten.Monitor().DeviceScaleFactor(); s != g.scale {
		g.scale, g.dirty = s, true
	}
	return w * g.scale, h * g.scale
}
