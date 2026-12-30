package host

import "time"

// The choices that keep the picture readable and the delay short, apart from the loop that uses them.

type rung struct {
	width, fps int
	min        int // link kbps it wants
}

// Frame rate goes before width: small text stops being readable.
var rungs = []rung{
	{1920, 60, 6000},
	{1920, 30, 3000},
	{1920, 20, 2400},
	{1600, 20, 1800},
	{1280, 20, 800},
	{1280, 15, 450},
	{960, 15, 220},
	{640, 10, 0},
}

const (
	downAfter = 500 * time.Millisecond
	upAfter   = 2 * time.Second
	slowFrame = 45 * time.Millisecond // scale+encode slower than this wants a smaller picture
	cpuRetry  = 30 * time.Second
)

func affordable(kbps int) int {
	for i, r := range rungs {
		if kbps >= r.min {
			return i
		}
	}
	return len(rungs) - 1
}

// ladder picks the rung, slowly enough not to flap.
type ladder struct {
	at        int // -1 before the first choice
	lowSince  time.Time
	highSince time.Time
	floor     int // best rung the CPU can feed
	floorSet  time.Time
}

func newLadder() ladder { return ladder{at: -1} }

// pick returns the rung for a link rate; work is what a frame costs now, 0 if unknown.
func (l *ladder) pick(now time.Time, kbps int, work time.Duration) rung {
	if l.floor > 0 && now.Sub(l.floorSet) > cpuRetry {
		l.floor = 0
	}
	if l.at >= 0 && work > slowFrame && rungs[l.at].width > 1280 && now.Sub(l.floorSet) > downAfter {
		for i := l.at + 1; i < len(rungs); i++ {
			if rungs[i].width < rungs[l.at].width {
				l.floor, l.floorSet, l.at = i, now, i
				break
			}
		}
	}
	want := max(affordable(kbps), l.floor)
	switch {
	case l.at < 0:
		l.at = want
	case want > l.at && kbps < rungs[l.at].min*85/100 || l.floor > l.at: // a margin, so it does not flap
		l.highSince = time.Time{}
		if l.lowSince.IsZero() {
			l.lowSince = now
		}
		if now.Sub(l.lowSince) >= downAfter {
			l.at, l.lowSince = want, time.Time{}
		}
	case want < l.at:
		l.lowSince = time.Time{}
		if l.highSince.IsZero() {
			l.highSince = now
		}
		if now.Sub(l.highSince) >= upAfter {
			l.at, l.highSince = want, time.Time{}
		}
	default:
		l.lowSince, l.highSince = time.Time{}, time.Time{}
	}
	return rungs[l.at]
}

// videoSize is the picture size for a screen at a rung width. A screen that fits is sent as it is, and
// the encoder pads it to 16: a viewer crops a decoded picture of pad16(screen) to the screen size.
// Scaled sizes are whole multiples of 16, so there the decoded size is the picture.
func videoSize(sw, sh, width int) (w, h int) {
	if sw <= width {
		return sw, sh
	}
	w = width &^ 15
	h = max((sh*w/sw+8)&^15, 16)
	if h > sh {
		h -= 16
	}
	return w, max(h, 16)
}

// encoderKbps leaves headroom under the link estimate for audio-free overheads: RTP, resends, input.
func encoderKbps(linkKbps int) int { return max(linkKbps*87/100, 100) }

// retune says whether to change the encoder's bitrate from applied: at once when the link shrank,
// in steps when it grew.
func retune(applied, target int, since time.Duration) (int, bool) {
	switch {
	case target < applied*92/100 && since >= 100*time.Millisecond:
		return target, true
	case target > applied*108/100 && since >= 500*time.Millisecond:
		return min(target, applied*5/4), true
	}
	return applied, false
}

// pacer counts what has been sent but the link cannot have carried yet. Captures wait while that is
// more than it carries in maxQueue, so a slow link drops frames instead of queueing them.
type pacer struct {
	bits float64
	last time.Time
}

const (
	maxQueue = 120 * time.Millisecond
	maxDebt  = 2 * time.Second // an estimate that collapsed must not stall the picture for longer
)

func (p *pacer) busy(now time.Time, linkKbps int) bool {
	rate := float64(linkKbps) * 1000
	if !p.last.IsZero() {
		p.bits = max(min(p.bits, rate*maxDebt.Seconds())-rate*now.Sub(p.last).Seconds(), 0)
	}
	p.last = now
	return p.bits > rate*maxQueue.Seconds()
}

func (p *pacer) sent(bytes int) { p.bits += float64(8 * bytes) }
