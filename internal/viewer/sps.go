package viewer

// codedSize reads the picture size from the sequence parameter set in an Annex B access unit.
func codedSize(au []byte) (w, h int, ok bool) {
	for i := 0; i+4 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 && au[i+3]&0x1f == 7 {
			return parseSPS(au[i+4 : min(len(au), i+4+128)])
		}
	}
	return 0, 0, false
}

type bits struct {
	b   []byte
	pos int
	bad bool
}

func (r *bits) u(n int) (v int) {
	for range n {
		if r.pos >= 8*len(r.b) {
			r.bad = true
			return 0
		}
		v = v<<1 | int(r.b[r.pos/8]>>(7-r.pos%8)&1)
		r.pos++
	}
	return v
}

// ue reads an Exp-Golomb number; 16 bits are far more than any size here needs.
func (r *bits) ue() int {
	n := 0
	for r.u(1) == 0 {
		if n++; n > 16 || r.bad {
			r.bad = true
			return 0
		}
	}
	return 1<<n - 1 + r.u(n)
}

func parseSPS(p []byte) (w, h int, ok bool) {
	var raw []byte
	for i, zeros := 0, 0; i < len(p); i++ {
		if zeros >= 2 && p[i] == 3 { // emulation prevention
			zeros = 0
			continue
		}
		if p[i] == 0 {
			zeros++
		} else {
			zeros = 0
		}
		raw = append(raw, p[i])
	}
	r := &bits{b: raw}
	profile := r.u(8)
	r.u(16)
	r.ue()
	switch profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128:
		if r.ue() == 3 {
			r.u(1)
		}
		r.ue()
		r.ue()
		r.u(1)
		if r.u(1) == 1 { // scaling matrices: no encoder we use writes them
			return 0, 0, false
		}
	}
	r.ue()
	switch r.ue() {
	case 0:
		r.ue()
	case 1:
		r.u(1)
		r.ue()
		r.ue()
		for n := r.ue(); n > 0 && !r.bad; n-- {
			r.ue()
		}
	}
	r.ue()
	r.u(1)
	mw, mh := r.ue()+1, r.ue()+1
	frames := r.u(1)
	if frames == 0 {
		r.u(1)
		mh *= 2
	}
	r.u(1)
	w, h = mw*16, mh*16
	if r.u(1) == 1 {
		left, right, top, bottom := r.ue(), r.ue(), r.ue(), r.ue()
		w -= 2 * (left + right)
		h -= 2 * (2 - frames) * (top + bottom)
	}
	return w, h, !r.bad && w > 0 && h > 0 && w <= 4096 && h <= 4096
}

// videoSize is how much of a cw x ch decoded picture is real. The encoder pads to whole 16-pixel blocks
// without saying so. The host's video is either the screen's own size or scaled to whole blocks, so
// only the first has anything to cut off.
func videoSize(sw, sh, cw, ch int) (int, int) {
	pad := func(n int) int { return (n + 15) &^ 15 }
	if sw > 0 && sh > 0 && pad(sw) == cw && pad(sh) == ch {
		return sw, sh
	}
	return cw, ch
}
