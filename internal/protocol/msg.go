// Package protocol defines the messages a viewer and a host exchange next to the video.
package protocol

import (
	"encoding/binary"
	"errors"
)

const (
	typeScreen    byte = 0x01
	typeCursor    byte = 0x02
	typeCursorPos byte = 0x03
	typeBye       byte = 0x04
	typeMouseMove byte = 0x20
	typeButton    byte = 0x21
	typeWheel     byte = 0x22
	typeKey       byte = 0x23
	typeRelease   byte = 0x24
	typePing      byte = 0x30
	typePong      byte = 0x31
	typeClipboard byte = 0x40
)

const (
	MaxClipboard = 256 << 10
	MaxCursor    = 128 // pixels a side
	MaxMessage   = 1 + MaxClipboard
)

var ErrBad = errors.New("protocol: bad message")

// Msg is one message. The first byte on the wire is its type.
type Msg interface{ append([]byte) []byte }

type (
	// Screen is the size of the host's screen; mouse positions use it.
	Screen struct{ W, H uint16 }
	// Cursor is the host's pointer picture, premultiplied RGBA.
	Cursor struct {
		HotX, HotY, W, H byte
		Pix              []byte
	}
	// CursorPos is where the host's own pointer is, for when someone moves it there.
	CursorPos struct {
		X, Y    uint16
		Visible bool
	}
	// Bye says the host ended the session on purpose: do not reconnect.
	Bye struct{}

	// MouseMove is numbered by package link, which drops one that a later one overtook.
	MouseMove struct{ X, Y, N uint16 }
	Button    struct {
		N    byte // 1 left, 2 right, 3 middle, 4 back, 5 forward
		Down bool
	}
	Wheel struct{ DX, DY int16 }
	Key   struct {
		VK   uint16
		Down bool
	}
	Release struct{} // lift everything held

	Ping      struct{ T uint64 }
	Pong      struct{ T uint64 }
	Clipboard struct{ Text string }
)

var be = binary.BigEndian

func flag(b bool) byte {
	if b {
		return 1
	}
	return 0
}

func u16s(b []byte, v ...uint16) []byte {
	for _, x := range v {
		b = be.AppendUint16(b, x)
	}
	return b
}

func (m Screen) append(b []byte) []byte { return u16s(append(b, typeScreen), m.W, m.H) }
func (m Cursor) append(b []byte) []byte {
	return append(append(b, typeCursor, m.HotX, m.HotY, m.W, m.H), m.Pix...)
}
func (m CursorPos) append(b []byte) []byte {
	return append(u16s(append(b, typeCursorPos), m.X, m.Y), flag(m.Visible))
}
func (Bye) append(b []byte) []byte         { return append(b, typeBye) }
func (m MouseMove) append(b []byte) []byte { return u16s(append(b, typeMouseMove), m.X, m.Y, m.N) }
func (m Button) append(b []byte) []byte    { return append(b, typeButton, m.N, flag(m.Down)) }
func (m Wheel) append(b []byte) []byte {
	return u16s(append(b, typeWheel), uint16(m.DX), uint16(m.DY))
}
func (m Key) append(b []byte) []byte       { return append(u16s(append(b, typeKey), m.VK), flag(m.Down)) }
func (Release) append(b []byte) []byte     { return append(b, typeRelease) }
func (m Ping) append(b []byte) []byte      { return be.AppendUint64(append(b, typePing), m.T) }
func (m Pong) append(b []byte) []byte      { return be.AppendUint64(append(b, typePong), m.T) }
func (m Clipboard) append(b []byte) []byte { return append(append(b, typeClipboard), m.Text...) }

// FromViewer reports whether m is input, which only a viewer may send.
func FromViewer(m Msg) bool {
	switch m.(type) {
	case MouseMove, Button, Wheel, Key, Release:
		return true
	}
	return false
}

func Marshal(m Msg) []byte { return m.append(nil) }

var sizes = map[byte]int{typeScreen: 4, typeCursorPos: 5, typeBye: 0, typeMouseMove: 6, typeButton: 2,
	typeWheel: 4, typeKey: 3, typeRelease: 0, typePing: 8, typePong: 8}

// Unmarshal checks everything: the bytes come from another PC. It does not keep b.
func Unmarshal(b []byte) (Msg, error) {
	if len(b) == 0 || len(b) > MaxMessage {
		return nil, ErrBad
	}
	t, p := b[0], b[1:]
	if n, fixed := sizes[t]; fixed && len(p) != n {
		return nil, ErrBad
	}
	switch t {
	case typeScreen:
		return Screen{be.Uint16(p), be.Uint16(p[2:])}, nil
	case typeCursor:
		if len(p) < 4 {
			return nil, ErrBad
		}
		m := Cursor{HotX: p[0], HotY: p[1], W: p[2], H: p[3]}
		if m.W == 0 || m.H == 0 || m.W > MaxCursor || m.H > MaxCursor || len(p)-4 != 4*int(m.W)*int(m.H) {
			return nil, ErrBad
		}
		m.Pix = append([]byte(nil), p[4:]...)
		return m, nil
	case typeCursorPos:
		return CursorPos{be.Uint16(p), be.Uint16(p[2:]), p[4] != 0}, nil
	case typeBye:
		return Bye{}, nil
	case typeMouseMove:
		return MouseMove{be.Uint16(p), be.Uint16(p[2:]), be.Uint16(p[4:])}, nil
	case typeButton:
		if p[0] < 1 || p[0] > 5 {
			return nil, ErrBad
		}
		return Button{p[0], p[1] != 0}, nil
	case typeWheel:
		return Wheel{int16(be.Uint16(p)), int16(be.Uint16(p[2:]))}, nil
	case typeKey:
		if vk := be.Uint16(p); vk == 0 || vk > 0xFE {
			return nil, ErrBad
		}
		return Key{be.Uint16(p), p[2] != 0}, nil
	case typeRelease:
		return Release{}, nil
	case typePing:
		return Ping{be.Uint64(p)}, nil
	case typePong:
		return Pong{be.Uint64(p)}, nil
	case typeClipboard:
		return Clipboard{string(p)}, nil
	}
	return nil, ErrBad
}
