package link

import (
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

const (
	maxPending  = 4096 // packets held while waiting for a lost one
	maxFrameLen = 8 << 20
)

// assembler turns RTP packets into whole video frames in order. A lost packet is asked for again;
// if it stays lost past giveUp, everything up to the next keyframe is dropped instead of freezing.
type assembler struct {
	pkts    map[uint16]*rtp.Packet
	next    uint16 // first packet of the next frame to deliver
	high    uint16 // newest packet seen
	started bool
	lost    bool // waiting for a keyframe
	missing map[uint16]*gap
	askedKF time.Time
}

type gap struct{ since, asked time.Time }

type assembled struct {
	frames [][]byte // Annex B, oldest first
	nack   []uint16
	pli    bool
}

func newAssembler() *assembler {
	return &assembler{pkts: map[uint16]*rtp.Packet{}, missing: map[uint16]*gap{}, lost: true}
}

func after(a, b uint16) bool { return int16(a-b) > 0 }

func (a *assembler) push(p *rtp.Packet, now time.Time) {
	n := p.SequenceNumber
	if !a.started {
		a.started, a.next, a.high = true, n, n-1
	}
	if after(a.next, n) || a.pkts[n] != nil {
		return
	}
	if n-a.next >= maxPending { // hopelessly behind, or a sender that skips numbers
		clear(a.pkts)
		clear(a.missing)
		a.next, a.high, a.lost = n, n-1, true
	}
	for s := a.high + 1; after(n, s); s++ {
		a.missing[s] = &gap{since: now}
	}
	if after(n, a.high) {
		a.high = n
	}
	delete(a.missing, n)
	a.pkts[n] = p
}

// poll returns what is ready and what to ask the sender for.
func (a *assembler) poll(now time.Time, rtt time.Duration) (out assembled) {
	for !a.lost {
		f, end, ok := a.frameAt(a.next)
		if !ok {
			break
		}
		a.drop(end + 1)
		if f == nil {
			a.lost = true
			break
		}
		out.frames = append(out.frames, f)
	}
	if !a.lost {
		giveUp := max(4*rtt, 400*time.Millisecond)
		for _, g := range a.missing {
			if now.Sub(g.since) > giveUp {
				a.lost = true
				break
			}
		}
	}
	if a.lost { // resume at the newest complete keyframe
		for s := a.high; a.started && !after(a.next, s); s-- {
			p := a.pkts[s]
			if p == nil || !startsKeyFrame(p.Payload) || (s != a.next && !a.endsFrame(s-1, p.Timestamp)) {
				continue
			}
			f, end, ok := a.frameAt(s)
			if !ok || f == nil {
				continue
			}
			a.lost = false
			a.drop(end + 1)
			out.frames = append(out.frames, f)
			more := a.poll(now, rtt)
			out.frames = append(out.frames, more.frames...)
			out.nack, out.pli = more.nack, more.pli
			return out
		}
		if now.Sub(a.askedKF) > max(2*rtt, 200*time.Millisecond) {
			a.askedKF, out.pli = now, true
		}
	}
	again := max(rtt*5/4, 30*time.Millisecond)
	for s, g := range a.missing {
		if now.Sub(g.asked) > again && len(out.nack) < 256 {
			g.asked = now
			out.nack = append(out.nack, s)
		}
	}
	return out
}

// endsFrame reports whether the packet before a keyframe start may be ignored: it closed the
// previous frame, or it is missing and so tells us nothing.
func (a *assembler) endsFrame(s uint16, ts uint32) bool {
	p := a.pkts[s]
	return p == nil || p.Marker || p.Timestamp != ts
}

// frameAt joins the packets from s up to the marker. ok is false while one is missing; a nil frame
// with ok true means the packets cannot be decoded.
func (a *assembler) frameAt(s uint16) (f []byte, end uint16, ok bool) {
	first := a.pkts[s]
	if first == nil {
		return nil, 0, false
	}
	for end = s; ; end++ {
		p := a.pkts[end]
		if p == nil {
			return nil, 0, false
		}
		if p.Timestamp != first.Timestamp {
			return nil, end - 1, true
		}
		if p.Marker {
			break
		}
	}
	var d codecs.H264Packet
	for i := s; ; i++ {
		if pl := a.pkts[i].Payload; len(pl) > 0 {
			b, err := d.Unmarshal(pl)
			if err != nil || len(f)+len(b) > maxFrameLen {
				return nil, end, true
			}
			f = append(f, b...)
		}
		if i == end {
			return f, end, true
		}
	}
}

func (a *assembler) drop(to uint16) {
	for ; a.next != to; a.next++ {
		delete(a.pkts, a.next)
		delete(a.missing, a.next)
	}
	if after(a.next, a.high+1) {
		a.high = a.next - 1
	}
}

// startsKeyFrame recognises the first packet of an IDR access unit: SPS alone, SPS in a STAP-A,
// or a bare IDR slice, whole or first fragment.
func startsKeyFrame(p []byte) bool {
	if len(p) < 2 {
		return false
	}
	switch t := p[0] & 31; t {
	case 5, 7:
		return true
	case 24:
		return len(p) > 3 && p[3]&31 == 7
	case 28:
		return p[1]&0x80 != 0 && p[1]&31 == 5
	}
	return false
}
