package capture

import (
	"bytes"
	"testing"

	"rap/internal/protocol"
)

func TestCursorShape(t *testing.T) {
	// BGRA pixels over black and over white: opaque red, clear, half white, inverting.
	black := []byte{0, 0, 255, 0, 0, 0, 0, 0, 128, 128, 128, 0, 255, 255, 255, 0}
	white := []byte{0, 0, 255, 0, 255, 255, 255, 0, 255, 255, 255, 0, 0, 0, 0, 0}
	got := shape(black, white, 4, 1, 9, 0)
	want := []byte{255, 0, 0, 255, 0, 0, 0, 0, 128, 128, 128, 128, 0, 0, 0, 255}
	if !bytes.Equal(got.Pix, want) || got.HotX != 3 {
		t.Fatalf("%+v", got)
	}
}

func TestCursorShapeShrinksHugeCursors(t *testing.T) {
	px := make([]byte, 4*256*256)
	got := shape(px, px, 256, 256, 200, 100)
	if got.W != protocol.MaxCursor || got.H != protocol.MaxCursor || got.HotX != 100 || got.HotY != 50 {
		t.Fatalf("%dx%d hot %d,%d", got.W, got.H, got.HotX, got.HotY)
	}
	if _, err := protocol.Unmarshal(protocol.Marshal(got)); err != nil {
		t.Fatal(err)
	}
}
