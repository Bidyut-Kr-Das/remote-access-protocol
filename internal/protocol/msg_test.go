package protocol

import (
	"bytes"
	"reflect"
	"testing"
)

var all = []Msg{Screen{1920, 1080}, Cursor{1, 2, 2, 1, []byte{1, 2, 3, 4, 5, 6, 7, 8}}, CursorPos{3, 4, true}, Bye{},
	MouseMove{5, 6, 7}, Button{2, true}, Wheel{-120, 240}, Key{0x41, true}, Release{}, Ping{7}, Pong{8}, Clipboard{"héllo"}}

func TestRoundTrip(t *testing.T) {
	for _, m := range all {
		b := Marshal(m)
		got, err := Unmarshal(b)
		if err != nil || !reflect.DeepEqual(got, m) {
			t.Errorf("%#v came back as %#v, %v", m, got, err)
		}
		if _, clip := m.(Clipboard); !clip {
			if _, err := Unmarshal(append(b, 0)); err == nil {
				t.Errorf("%#v accepted a trailing byte", m)
			}
		}
	}
}

func TestRejects(t *testing.T) {
	for _, b := range [][]byte{nil, {0x99}, {typeButton, 0, 1}, {typeButton, 6, 1}, {typeKey, 0, 0, 1}, {typeKey, 1, 0, 1},
		{typeCursor, 0, 0, 255, 255}, {typeCursor, 0, 0, 0, 0}, append([]byte{typeClipboard}, make([]byte, MaxClipboard+1)...)} {
		if m, err := Unmarshal(b); err == nil {
			t.Errorf("% x accepted as %#v", b[:min(len(b), 8)], m)
		}
	}
}

func FuzzUnmarshal(f *testing.F) {
	for _, m := range all {
		f.Add(Marshal(m))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := Unmarshal(b)
		if err != nil {
			return
		}
		if again, err := Unmarshal(Marshal(m)); err != nil || !bytes.Equal(Marshal(again), Marshal(m)) {
			t.Fatalf("% x does not survive a round trip", b)
		}
	})
}
