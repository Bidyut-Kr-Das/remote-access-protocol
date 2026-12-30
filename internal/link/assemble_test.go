package link

import (
	"bytes"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
)

// packets splits frames as the sender does. Sequence numbers start just below the wrap.
func packets(frames [][]byte) (ps []*rtp.Packet) {
	z := rtp.NewPacketizer(1200, 96, 1, &codecs.H264Payloader{}, rtp.NewFixedSequencer(65500), 90000)
	for _, f := range frames {
		ps = append(ps, z.Packetize(f, 3000)...)
	}
	return ps
}

func stream(n, keyEvery int) (fs [][]byte) {
	for i := range n {
		fs = append(fs, fakeFrame(i, 500+rand.IntN(6000), i%keyEvery == 0))
	}
	return fs
}

// run feeds packets one per ms and answers resend requests after a round trip, unless never says no.
func run(t *testing.T, ps []*rtp.Packet, drop func(i int) bool, never func(i int) bool) (got []int, plis int) {
	t.Helper()
	const rtt = 40 * time.Millisecond
	a, now := newAssembler(), time.Unix(1000, 0)
	bySeq := map[uint16]int{}
	resend := map[int][]*rtp.Packet{}
	for i, p := range ps {
		bySeq[p.SequenceNumber] = i
	}
	for i := 0; i < len(ps)+1500; i++ {
		now = now.Add(time.Millisecond)
		if i < len(ps) && !drop(i) {
			a.push(ps[i], now)
		}
		for _, p := range resend[i] {
			a.push(p, now)
		}
		out := a.poll(now, rtt)
		if out.pli {
			plis++
		}
		for _, s := range out.nack {
			if k, ok := bySeq[s]; ok && !never(k) {
				resend[i+40] = append(resend[i+40], ps[k])
			}
		}
		for _, f := range out.frames {
			n, _, _, err := parseFrame(f)
			if err != nil {
				t.Fatal("damaged frame:", err)
			}
			got = append(got, n)
		}
	}
	if len(a.pkts) > 0 || len(a.missing) > 0 {
		t.Errorf("%d packets and %d gaps left over", len(a.pkts), len(a.missing))
	}
	return got, plis
}

func no(int) bool { return false }

func TestAssembler(t *testing.T) {
	fs := stream(300, 1000)
	ps := packets(fs)
	inOrder := func(name string, got []int) {
		if len(got) != len(fs) {
			t.Errorf("%s: %d of %d frames", name, len(got), len(fs))
		}
		for i, n := range got {
			if n != i {
				t.Fatalf("%s: frame %d came at place %d", name, n, i)
			}
		}
	}
	got, plis := run(t, ps, no, no)
	inOrder("clean, over the wrap", got)
	if plis > 1 {
		t.Errorf("%d keyframe requests on a clean stream", plis)
	}
	got, _ = run(t, ps, func(i int) bool { return i > 5 && rand.IntN(20) == 0 }, no)
	inOrder("5% lost, all resent", got)

	mixed := append([]*rtp.Packet(nil), ps...)
	for i := 10; i+4 < len(mixed); i += 5 {
		rand.Shuffle(4, func(a, b int) { mixed[i+a], mixed[i+b] = mixed[i+b], mixed[i+a] })
	}
	got, _ = run(t, mixed, no, no)
	inOrder("reordered", got)
	got, _ = run(t, append(append([]*rtp.Packet(nil), ps[:200]...), append(ps[150:200:200], ps[200:]...)...), no, no)
	inOrder("duplicates", got)
}

func TestAssemblerResumesAtKeyframe(t *testing.T) {
	fs := stream(300, 100) // keyframes 0, 100, 200
	ps := packets(fs)
	gone := func(i int) bool { return i >= 60 && i < 64 }
	got, plis := run(t, ps, gone, gone)
	if plis == 0 {
		t.Error("no keyframe asked for")
	}
	at := 0
	for i := 1; i < len(got); i++ {
		if got[i] != got[i-1]+1 {
			if at != 0 || got[i]%100 != 0 {
				t.Fatalf("jumped from frame %d to %d", got[i-1], got[i])
			}
			at = got[i]
		}
	}
	if at == 0 || got[len(got)-1] != 299 {
		t.Errorf("resumed at %d, ended at %d", at, got[len(got)-1])
	}
}

func FuzzAssembler(f *testing.F) {
	f.Add([]byte{0, 0, 1, 0x65, 1, 2, 1, 1, 0x7c, 0x85, 9, 9})
	f.Fuzz(func(t *testing.T, in []byte) {
		a, now := newAssembler(), time.Unix(1000, 0)
		for len(in) > 4 {
			n := min(int(in[3])%32, len(in)-4)
			a.push(&rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(in[0]) << (in[2] & 8), Timestamp: uint32(in[1]) & 3, Marker: in[2]&1 != 0},
				Payload: bytes.Clone(in[4 : 4+n])}, now)
			now = now.Add(time.Duration(in[2]) * time.Millisecond)
			if out := a.poll(now, 20*time.Millisecond); len(out.nack) > 256 {
				t.Fatal("too many resend requests")
			}
			if len(a.pkts) > maxPending+1 || len(a.missing) > maxPending+1 {
				t.Fatal("grows without limit")
			}
			in = in[4+n:]
		}
	})
}

// TestAssemblerIsNeverSlow feeds hostile packets: every one looks like the start of a keyframe, none ends it.
func TestAssemblerIsNeverSlow(t *testing.T) {
	if testing.Short() {
		t.Skip("speed depends on the PC")
	}
	for name, next := range map[string]func(i int) *rtp.Packet{
		"no end": func(i int) *rtp.Packet {
			return &rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(i)}, Payload: []byte{0x65, 1, 2}}
		},
		"gaps": func(i int) *rtp.Packet {
			return &rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(2 * i), Timestamp: uint32(i)}, Payload: []byte{0x65, 1, 2}}
		},
		"random": func(i int) *rtp.Packet {
			return &rtp.Packet{Header: rtp.Header{SequenceNumber: uint16(rand.Uint32()), Timestamp: rand.Uint32N(3), Marker: rand.IntN(9) == 0}, Payload: []byte{0x65, 1, 2}}
		},
	} {
		a, now := newAssembler(), time.Unix(1000, 0)
		start, worst := time.Now(), time.Duration(0)
		n := 0
		for ; n < 20000 && time.Since(start) < 5*time.Second; n++ {
			s := time.Now()
			a.push(next(n), now)
			a.poll(now, 20*time.Millisecond)
			now = now.Add(200 * time.Microsecond)
			worst = max(worst, time.Since(s))
		}
		each := time.Since(start) / time.Duration(n)
		t.Logf("%s: %v a packet, worst %v, %d packets", name, each, worst, n)
		if each > time.Millisecond { // about 0.2 ms on a fast PC; this catches a blow-up, not a slow PC
			t.Errorf("%s: too slow", name)
		}
	}
}
