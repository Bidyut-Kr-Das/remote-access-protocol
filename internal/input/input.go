// Package input injects remote mouse/key messages and tracks held state.
package input

import "rap/internal/protocol"

const (
	MouseMoveF   = 0x0001
	MouseAbsF    = 0x8000
	MouseLDown   = 0x0002
	MouseLUp     = 0x0004
	MouseRDown   = 0x0008
	MouseRUp     = 0x0010
	MouseMDown   = 0x0020
	MouseMUp     = 0x0040
	MouseXDown   = 0x0080
	MouseXUp     = 0x0100
	MouseWheelF  = 0x0800
	MouseHWheelF = 0x1000

	KeyExtended = 0x0001
	KeyUp       = 0x0002
	KeyScancode = 0x0008
)

type Event struct {
	Mouse bool
	X, Y  int32  // absolute 0..65535 for moves
	Flags uint32 // Mouse*F or Key* values above
	Scan  uint16
	VK    uint16 // only for keys that have no scan code
	Wheel int32  // wheel delta, or which X button
}

// Send and ScanOf are replaced on Windows by sendinput_windows.go.
var Send = func(ev []Event) {}
var ScanOf = func(vk uint16) uint16 { return vk }

// Injector is not safe for concurrent use.
type Injector struct {
	W, H    uint16
	held    map[uint16]bool
	buttons [6]bool
}

func NewInjector(w, h uint16) *Injector {
	return &Injector{W: w, H: h, held: map[uint16]bool{}}
}

func button(n byte, down bool) Event {
	ev := [6][2]uint32{1: {MouseLUp, MouseLDown}, {MouseRUp, MouseRDown}, {MouseMUp, MouseMDown},
		{MouseXUp, MouseXDown}, {MouseXUp, MouseXDown}}
	e := Event{Mouse: true, Flags: ev[n][0]}
	if down {
		e.Flags = ev[n][1]
	}
	if n > 3 {
		e.Wheel = int32(n - 3) // XBUTTON1, XBUTTON2
	}
	return e
}

func scale(v, n uint16) int32 {
	if n < 2 {
		return 0
	}
	if v > n-1 {
		v = n - 1
	}
	return int32(uint32(v) * 65535 / uint32(n-1))
}

func (i *Injector) key(vk uint16, down bool) Event {
	e := Event{Flags: KeyScancode, Scan: ScanOf(vk)}
	if e.Scan == 0 {
		e = Event{VK: vk}
	}
	if IsExtended(vk) {
		e.Flags |= KeyExtended
	}
	if !down {
		e.Flags |= KeyUp
	}
	return e
}

func (i *Injector) Apply(m protocol.Msg) {
	switch m := m.(type) {
	case protocol.MouseMove:
		Send([]Event{{Mouse: true, X: scale(m.X, i.W), Y: scale(m.Y, i.H), Flags: MouseMoveF | MouseAbsF}})
	case protocol.Button:
		if m.N < 1 || m.N > 5 {
			return
		}
		i.buttons[m.N] = m.Down
		Send([]Event{button(m.N, m.Down)})
	case protocol.Wheel:
		if m.DY != 0 {
			Send([]Event{{Mouse: true, Flags: MouseWheelF, Wheel: int32(m.DY)}})
		}
		if m.DX != 0 {
			Send([]Event{{Mouse: true, Flags: MouseHWheelF, Wheel: int32(m.DX)}})
		}
	case protocol.Key:
		if m.Down {
			i.held[m.VK] = true
		} else {
			delete(i.held, m.VK)
		}
		Send([]Event{i.key(m.VK, m.Down)})
	case protocol.Release:
		i.Release()
	}
}

// Release sends up for every held key/button, then clears.
func (i *Injector) Release() {
	var ev []Event
	for vk := range i.held {
		ev = append(ev, i.key(vk, false))
	}
	for n := range byte(len(i.buttons)) {
		if i.buttons[n] {
			ev = append(ev, button(n, false))
		}
	}
	clear(i.held)
	i.buttons = [6]bool{}
	if len(ev) > 0 {
		Send(ev)
	}
}

func IsExtended(vk uint16) bool {
	switch {
	case vk >= 0x21 && vk <= 0x28:
	case vk == 0x2C, vk == 0x2D, vk == 0x2E, vk == 0x5B, vk == 0x5C, vk == 0x5D,
		vk == 0x6F, vk == 0x90, vk == 0xA3, vk == 0xA5:
	default:
		return false
	}
	return true
}
