package viewer

import (
	"sync"
	"time"

	"rap/internal/protocol"
)

const moveEvery = 8 * time.Millisecond

// input turns local events into messages. It remembers what is down on the other PC so that nothing
// stays down there. Events arrive from the window thread, the hook thread and a timer.
type input struct {
	send  func(protocol.Msg) // must not block
	now   func() time.Time
	after func(time.Duration, func())

	mu       sync.Mutex
	active   bool // focused, visible and connected
	keys     map[uint16]bool
	buttons  [6]bool
	pending  *protocol.MouseMove
	armed    bool
	lastMove time.Time
}

func newInput(send func(protocol.Msg)) *input {
	return &input{send: send, now: time.Now, keys: map[uint16]bool{},
		after: func(d time.Duration, f func()) { time.AfterFunc(d, f) }}
}

func (in *input) SetActive(on bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.active && !on {
		in.pending = nil
		clear(in.keys)
		in.buttons = [6]bool{}
		in.send(protocol.Release{})
	}
	in.active = on
}

// Key forwards a key press, repeats included. A release is sent only for a key that was sent down.
func (in *input) Key(vk uint16, down bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if !in.active || vk == 0 || vk > 0xFE || !down && !in.keys[vk] {
		return
	}
	if down {
		in.keys[vk] = true
	} else {
		delete(in.keys, vk)
	}
	in.send(protocol.Key{VK: vk, Down: down})
}

// Lift lets go of everything on the other PC, for when the releases will not be seen here.
func (in *input) Lift() {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.active {
		clear(in.keys)
		in.buttons = [6]bool{}
		in.send(protocol.Release{})
	}
}

// Move sends at most one position per moveEvery, and always the last one.
func (in *input) Move(x, y uint16) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if !in.active {
		return
	}
	in.pending = &protocol.MouseMove{X: x, Y: y}
	if wait := moveEvery - in.now().Sub(in.lastMove); wait <= 0 {
		in.flush()
	} else if !in.armed {
		in.armed = true
		in.after(wait, func() {
			in.mu.Lock()
			defer in.mu.Unlock()
			in.armed = false
			in.flush()
		})
	}
}

func (in *input) flush() {
	if in.pending != nil {
		in.send(*in.pending)
		in.pending, in.lastMove = nil, in.now()
	}
}

// Button sends the position first, so the click lands where it was made.
func (in *input) Button(n byte, down bool, x, y uint16) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if !in.active || n < 1 || n > 5 || !down && !in.buttons[n] {
		return
	}
	in.pending = &protocol.MouseMove{X: x, Y: y}
	in.flush()
	in.buttons[n] = down
	in.send(protocol.Button{N: n, Down: down})
}

func (in *input) Wheel(dx, dy int16, x, y uint16) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if !in.active {
		return
	}
	in.pending = &protocol.MouseMove{X: x, Y: y}
	in.flush()
	in.send(protocol.Wheel{DX: dx, DY: dy})
}

// Held reports whether any mouse button is down on the other PC.
func (in *input) Held() bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.buttons != [6]bool{}
}

const (
	vkDelete   = 0x2E
	vkF11      = 0x7A
	vkLControl = 0xA2
	vkRControl = 0xA3
	vkLMenu    = 0xA4
	vkRMenu    = 0xA5
	altGrScan  = 0x21D // the Left Ctrl that Windows makes up in front of AltGr
)

type keyAction int

const (
	keyPass    keyAction = iota // leave it to Windows
	keySwallow                  // eat it, send nothing
	keyForward                  // eat it and send it
	keyFullscreen
	keySecure // Ctrl+Alt+Del: leave it to Windows, and lift what was sent
)

// keyFilter decides what the keyboard hook does with each event.
type keyFilter struct{ eaten map[uint32]bool }

// down is whether Windows already sees the key as held, which it never does for a key that was eaten.
// Passing such a key's events through is what keeps a modifier from sticking on this PC.
func (f *keyFilter) filter(vk, scan uint32, up, foreground, down bool) keyAction {
	if up {
		if !f.eaten[vk] || down {
			return keyPass
		}
		delete(f.eaten, vk)
		switch {
		case vk == vkF11, vk == vkLControl && scan == altGrScan, !foreground:
			return keySwallow
		}
		return keyForward
	}
	if !foreground || down {
		delete(f.eaten, vk)
		return keyPass
	}
	// Ctrl+Alt+Del belongs to this PC.
	if vk == vkDelete && (f.eaten[vkLControl] || f.eaten[vkRControl]) && (f.eaten[vkLMenu] || f.eaten[vkRMenu]) {
		return keySecure
	}
	repeat := f.eaten[vk]
	if f.eaten == nil {
		f.eaten = map[uint32]bool{}
	}
	f.eaten[vk] = true
	switch {
	case vk == vkF11 && !repeat:
		return keyFullscreen
	case vk == vkF11, vk == vkLControl && scan == altGrScan: // the other PC's layout adds its own
		return keySwallow
	}
	return keyForward
}
