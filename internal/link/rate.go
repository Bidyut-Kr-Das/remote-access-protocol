package link

import (
	"slices"
	"sync"
	"time"

	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
)

const twccURI = "http://www.ietf.org/id/draft-holmer-rmcat-transport-wide-cc-extensions-01"

const (
	queueHigh = 50 * time.Millisecond // packets wait this long somewhere: too fast
	queueLow  = 25 * time.Millisecond
	paceTimes = 2.5 // a frame leaves at this multiple of the estimate, so keyframes do not flood the link
	paceLong  = 1.2 // the same once a burst has lasted paceBurst: slow links have room for little more
	paceBurst = 100 * time.Millisecond
	window    = 500 * time.Millisecond
)

// rate estimates what the link carries. Every packet's trip is compared with the fastest recent one:
// a longer trip means a queue is building up, long before packets get lost. A quiet screen says
// nothing about the link, so the estimate holds then, and it grows only while it is being used.
type rate struct {
	mu     sync.Mutex
	now    func() time.Time
	kbps   float64
	top    float64 // where the link last proved too slow
	topAt  time.Time
	grown  time.Time
	cutAt  time.Time
	high   int                  // feedbacks in a row that saw a queue
	sent   map[uint16]departure // by transport-wide sequence number
	base   [2]time.Duration     // fastest trip in the running and the previous 5 s
	baseAt time.Time
	queue  time.Duration
	loss   float64 // share of packets, averaged over some seconds, without those a full queue dropped
	acked  []arrival
	fates  []fate // of the last second
	paced  time.Time
	burst  time.Time // since when packets have been waiting for each other
	lastSN uint16
	any    bool
}

type departure struct {
	at   time.Time
	size int
}

type arrival struct {
	sent, at time.Time // at is on the other PC's clock
	size     int
}

type fate struct {
	at        time.Time
	got, lost int
}

func newRate() *rate {
	return &rate{now: time.Now, kbps: startKbps, sent: map[uint16]departure{}}
}

func (r *rate) get() int { r.mu.Lock(); defer r.mu.Unlock(); return int(r.kbps) }

// The four methods below make it Pion's cc.BandwidthEstimator.

func (r *rate) AddStream(info *interceptor.StreamInfo, w interceptor.RTPWriter) interceptor.RTPWriter {
	ext := uint8(0)
	for _, e := range info.RTPHeaderExtensions {
		if e.URI == twccURI {
			ext = uint8(e.ID)
		}
	}
	return interceptor.RTPWriterFunc(func(h *rtp.Header, p []byte, a interceptor.Attributes) (int, error) {
		size := h.MarshalSize() + len(p)
		time.Sleep(r.pace(h.SequenceNumber, size))
		var tcc rtp.TransportCCExtension
		if ext != 0 && tcc.Unmarshal(h.GetExtension(ext)) == nil {
			r.mu.Lock()
			r.sent[tcc.TransportSequence] = departure{r.now(), size}
			delete(r.sent, tcc.TransportSequence-20000) // never answered
			r.mu.Unlock()
		}
		return w.Write(h, p, a)
	})
}

func (r *rate) WriteRTCP(ps []rtcp.Packet, _ interceptor.Attributes) error {
	for _, p := range ps {
		if fb, ok := p.(*rtcp.TransportLayerCC); ok {
			got, lost := r.match(fb)
			r.feedback(got, lost)
		}
	}
	return nil
}

func (r *rate) GetTargetBitrate() int            { return r.get() * 1000 }
func (r *rate) OnTargetBitrateChange(func(int))  {}
func (r *rate) GetStats() map[string]interface{} { return nil }
func (r *rate) Close() error                     { return nil }

// pace says how long to hold a packet back. A resent one goes at once; it is late already.
func (r *rate) pace(sn uint16, size int) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if r.paced.Before(now) {
		r.paced, r.burst = now, now
	}
	times := paceTimes
	if now.Sub(r.burst) > paceBurst {
		times = paceLong
	}
	perByte := time.Duration(float64(8*time.Millisecond) / (r.kbps * times))
	r.paced = r.paced.Add(time.Duration(size) * perByte)
	if r.any && !after(sn, r.lastSN) {
		return 0
	}
	r.any, r.lastSN = true, sn
	return max(r.paced.Sub(now)-2*time.Millisecond, 0)
}

// match pairs the arrival times in a feedback packet with what was sent.
func (r *rate) match(fb *rtcp.TransportLayerCC) (got []arrival, lost int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	at := time.Unix(0, 0).Add(time.Duration(fb.ReferenceTime) * 64 * time.Millisecond)
	sn, left, d := fb.BaseSequenceNumber, int(fb.PacketStatusCount), 0
	one := func(symbol uint16) {
		if left == 0 {
			return
		}
		left--
		s, known := r.sent[sn]
		delete(r.sent, sn)
		sn++
		if symbol != rtcp.TypeTCCPacketReceivedSmallDelta && symbol != rtcp.TypeTCCPacketReceivedLargeDelta {
			if known {
				lost++
			}
			return
		}
		if d < len(fb.RecvDeltas) {
			at = at.Add(time.Duration(fb.RecvDeltas[d].Delta) * time.Microsecond)
			d++
		}
		if known {
			got = append(got, arrival{s.at, at, s.size})
		}
	}
	for _, c := range fb.PacketChunks {
		switch c := c.(type) {
		case *rtcp.RunLengthChunk:
			for range c.RunLength {
				one(c.PacketStatusSymbol)
			}
		case *rtcp.StatusVectorChunk:
			for _, s := range c.SymbolList {
				one(s)
			}
		}
	}
	return got, lost
}

// feedback is the decision, made about 20 times a second.
func (r *rate) feedback(got []arrival, lost int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	r.fates = append(r.fates, fate{now, len(got), lost})
	r.fates = slices.DeleteFunc(r.fates, func(f fate) bool { return now.Sub(f.at) > time.Second })
	if len(got) == 0 {
		return
	}
	lag := now.Sub(got[len(got)-1].sent) // a round trip and up to 50 ms
	trips := make([]time.Duration, len(got))
	for i, a := range got {
		trips[i] = a.at.Sub(a.sent)
	}
	slices.Sort(trips)
	if now.Sub(r.baseAt) > 5*time.Second {
		if r.baseAt.IsZero() {
			r.base[0] = trips[0]
		}
		r.base[1], r.base[0], r.baseAt = r.base[0], trips[0], now
	}
	r.base[0] = min(r.base[0], trips[0])
	// Near the shortest trip, not the average: packets of one frame always queue behind each other, only
	// a queue that never empties means the link is too slow.
	queue := trips[len(trips)/8] - min(r.base[0], r.base[1])

	r.acked = append(r.acked, got...)
	newest := got[len(got)-1].at
	r.acked = slices.DeleteFunc(r.acked, func(a arrival) bool { return newest.Sub(a.at) > window })
	bytes := 0
	for _, a := range r.acked {
		bytes += a.size
	}
	carried := float64(bytes) * 8 / float64(window.Milliseconds())
	used := carried > r.kbps/2

	n, gone := 0, 0
	for _, f := range r.fates {
		n, gone = n+f.got+f.lost, gone+f.lost
	}
	lossy := n >= 40 && gone*10 > n

	packet := time.Duration(1200*8/r.kbps) * time.Millisecond // on a slow link even one packet takes a while
	draining := queue < r.queue-time.Millisecond              // the last cut is working, give it time
	r.queue = queue
	if queue > queueHigh+3*packet && !draining {
		r.high++
	} else {
		r.high = 0
	}
	if r.high == 0 && now.Sub(r.cutAt) > time.Second {
		r.loss += (float64(lost)/float64(len(got)+lost) - r.loss) * min(float64(len(got)+lost)/600, 1)
	}

	// While a queue stands, what gets through is exactly what the link carries. Once below that, the
	// queue needs time to drain; cutting further would only lose picture quality.
	since := now.Sub(r.cutAt)
	slow := r.high >= 2 && since > 300*time.Millisecond && (r.kbps > 0.9*carried || since > 1500*time.Millisecond)
	switch {
	case slow, lossy && since > 1500*time.Millisecond:
		to := 0.8 * r.kbps
		r.top = r.kbps
		if used && slow {
			to = min(max(0.8*carried, 0.2*r.kbps), 0.9*r.kbps)
			r.top = carried
		}
		r.topAt, r.cutAt = now, now
		r.kbps, r.grown = max(to, MinKbps), now
	case queue < queueLow+packet && used && !lossy:
		speed := 1.5 // a second; doubles in under half a second until the link first pushes back
		if !r.topAt.IsZero() {
			speed = 0.6
			if now.Sub(r.topAt) < 30*time.Second && r.kbps > 0.85*r.top && r.kbps < 1.15*r.top {
				speed = 0.06 // close to where it failed: feel the way
			}
		}
		// A far link shows only later that it was too much, so go up more slowly there.
		speed *= min(1, float64(100*time.Millisecond)/float64(lag+1))
		r.kbps = min(r.kbps*(1+speed*min(now.Sub(r.grown).Seconds(), 0.2)), MaxKbps)
		r.grown = now
	default:
		r.grown = now
	}
	if lag > 100*time.Millisecond && r.loss > 0.004 {
		// Every packet a frame loses costs it a round trip. Far away, smaller frames that mostly arrive
		// whole feel better than sharper ones that mostly wait: about a third may need a resend.
		perFrame := 0.35 / r.loss
		r.kbps = min(r.kbps, max(perFrame*1200*8/1000*45, 1000))
	}
}
