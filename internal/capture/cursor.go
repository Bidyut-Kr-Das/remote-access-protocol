package capture

import "rap/internal/protocol"

// PointerState is where the pointer is on the primary display and what it looks like.
type PointerState struct {
	Shape   uintptr // changes when the picture does
	X, Y    int
	Visible bool
}

// shape turns two renderings of a cursor, BGRA over black and over white, into premultiplied RGBA of
// at most protocol.MaxCursor a side. Drawing it twice covers alpha, masked and monochrome cursors alike.
func shape(black, white []byte, w, h, hotX, hotY int) protocol.Cursor {
	pix := make([]byte, 4*w*h)
	var inverted []int
	for i := 0; i < len(pix); i += 4 {
		d := int(white[i+1]) - int(black[i+1])
		if d < 0 { // inverts what is under it (the text I-beam): no such thing on the viewer, so black
			pix[i+3] = 255
			inverted = append(inverted, i/4)
			continue
		}
		pix[i], pix[i+1], pix[i+2], pix[i+3] = black[i+2], black[i+1], black[i], byte(255-d)
	}
	for _, p := range inverted { // white rim, so it shows on dark backgrounds too
		for _, q := range [4][2]int{{p%w - 1, p / w}, {p%w + 1, p / w}, {p % w, p/w - 1}, {p % w, p/w + 1}} {
			if i := 4 * (q[1]*w + q[0]); q[0] >= 0 && q[0] < w && q[1] >= 0 && q[1] < h && pix[i+3] == 0 {
				pix[i], pix[i+1], pix[i+2], pix[i+3] = 255, 255, 255, 255
			}
		}
	}
	if k := (max(w, h) + protocol.MaxCursor - 1) / protocol.MaxCursor; k > 1 { // huge accessibility cursors
		sw, sh := (w+k-1)/k, (h+k-1)/k
		small := make([]byte, 4*sw*sh)
		for y := range sh {
			for x := range sw {
				var sum [4]int
				for dy := range k {
					for dx := range k {
						if x*k+dx < w && y*k+dy < h {
							for c := range 4 {
								sum[c] += int(pix[4*((y*k+dy)*w+x*k+dx)+c])
							}
						}
					}
				}
				for c := range 4 {
					small[4*(y*sw+x)+c] = byte(sum[c] / (k * k))
				}
			}
		}
		pix, w, h, hotX, hotY = small, sw, sh, hotX/k, hotY/k
	}
	return protocol.Cursor{HotX: byte(min(max(hotX, 0), w-1)), HotY: byte(min(max(hotY, 0), h-1)), W: byte(w), H: byte(h), Pix: pix}
}
