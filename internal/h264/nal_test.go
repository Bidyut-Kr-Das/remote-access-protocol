package h264

import (
	"bytes"
	"testing"
)

func TestNAL(t *testing.T) {
	sps := []byte{0, 0, 0, 1, 0x67, 1}
	idr := []byte{0, 0, 1, 0x65, 2, 3}
	p := []byte{0, 0, 0, 1, 0x41, 4}
	fill := []byte{0, 0, 0, 1, 0x0c, 0xff, 0xff, 0x80}
	join := func(b ...[]byte) []byte { return bytes.Join(b, nil) }
	if !IsKeyFrame(join(sps, idr)) || IsKeyFrame(join(sps, p, fill)) || IsKeyFrame(nil) || IsKeyFrame([]byte{0, 0, 1}) {
		t.Error("IsKeyFrame")
	}
	for _, c := range []struct{ in, want []byte }{
		{join(sps, idr, fill), join(sps, idr)},
		{join(fill, p, fill, p), join(p, p)},
		{join(p), join(p)},
		{[]byte{1, 2}, []byte{1, 2}},
		{nil, nil},
	} {
		if got := dropFiller(bytes.Clone(c.in)); !bytes.Equal(got, c.want) {
			t.Errorf("dropFiller(%x) = %x, want %x", c.in, got, c.want)
		}
	}
}
