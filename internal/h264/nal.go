package h264

// IsKeyFrame reports whether the Annex B access unit holds an IDR slice (NAL type 5).
func IsKeyFrame(au []byte) bool { return hasNAL(au, 5) }

func hasNAL(au []byte, typ byte) bool {
	for i := 0; i+3 < len(au); i++ {
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 {
			if au[i+3]&0x1f == typ {
				return true
			}
			i += 2
		}
	}
	return false
}

// dropFiller removes filler NAL units (type 12) in place. AMD's CBR padding
// wastes bandwidth and makes the Microsoft decoder hold the frame back one AU.
func dropFiller(au []byte) []byte {
	out, from, typ := au[:0], 0, byte(0)
	for i := 0; i+3 < len(au); i++ {
		if au[i] != 0 || au[i+1] != 0 || au[i+2] != 1 {
			continue
		}
		start := i
		if i > 0 && au[i-1] == 0 { // 4-byte start code
			start--
		}
		next := au[i+3] & 0x1f
		if typ != 12 {
			out = append(out, au[from:start]...)
		}
		from, typ = start, next
		i += 2
	}
	if typ != 12 {
		out = append(out, au[from:]...)
	}
	return out
}
