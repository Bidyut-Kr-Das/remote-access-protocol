package h264

import (
	"bytes"
	"testing"
)

func TestDecodeBounds(t *testing.T) {
	if !Available() {
		t.Skip("Media Foundation H.264 not available")
	}
	d, err := NewDecoder()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	au := []byte{0, 0, 1, 0x65}
	for _, c := range [][2]int{{0, 1}, {1, 0}, {-1, 1}, {65535, 65535}, {4097, 16}, {4096, 4096}} {
		if _, err := d.Decode(au, c[0], c[1]); err == nil {
			t.Errorf("%v accepted", c)
		}
	}
	if _, err := d.Decode(make([]byte, maxAU+1), 16, 16); err == nil {
		t.Error("oversized AU accepted")
	}
}

// FuzzDecode feeds a decoder a good IDR, then hostile bytes: errors are fine, crashes are not.
func FuzzDecode(f *testing.F) {
	if !Available() {
		f.Skip("Media Foundation H.264 not available")
	}
	e, err := newEncoder(64, 64, 30, 500, backendSoftware)
	if err != nil {
		f.Fatal(err)
	}
	idr, err := e.Encode(movingRect(64, 64, 0))
	if err != nil {
		f.Fatal(err)
	}
	p, err := e.Encode(movingRect(64, 64, 1))
	if err != nil {
		f.Fatal(err)
	}
	e.Close()
	flipped := bytes.Clone(idr)
	for i := 8; i < len(flipped); i += 7 {
		flipped[i] ^= 0x55
	}
	for _, seed := range [][]byte{idr, p, idr[:len(idr)/2], flipped, append(bytes.Clone(idr[:20]), p...)} {
		f.Add(seed, uint16(64), uint16(64))
	}
	f.Add(idr, uint16(63), uint16(1))
	f.Add(idr, uint16(4000), uint16(2000))
	f.Fuzz(func(t *testing.T, au []byte, w, h uint16) {
		d, err := NewDecoder()
		if err != nil {
			t.Skip(err)
		}
		defer d.Close()
		for _, in := range [][]byte{au, idr, au, p} {
			img, err := d.Decode(in, int(w), int(h))
			if err == nil && img != nil && len(img.Pix) != 4*int(w)*int(h) {
				t.Fatalf("bad image %v", img.Rect)
			}
		}
	})
}
