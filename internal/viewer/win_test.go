package viewer

import (
	"testing"

	"rap/internal/protocol"
)

func TestMakeCursor(t *testing.T) {
	c := &protocol.Cursor{W: 32, H: 32, HotX: 31, HotY: 31, Pix: make([]byte, 4*32*32)}
	for _, k := range []float64{0.75, 1, 4, 100} {
		h := makeCursor(c, k)
		if h == 0 {
			t.Fatal("no cursor at", k)
		}
		pDestroyIcon.Call(h)
	}
}
