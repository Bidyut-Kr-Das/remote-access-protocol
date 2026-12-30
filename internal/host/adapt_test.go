package host

import (
	"testing"
	"time"
)

func TestLadder(t *testing.T) {
	const s = time.Second
	l, t0 := newLadder(), time.Unix(1000, 0)
	for i, c := range []struct {
		at    time.Duration
		kbps  int
		work  time.Duration
		width int
		fps   int
	}{
		{0, 3000, 0, 1920, 30},     // first choice is immediate
		{3 * s, 7000, 0, 1920, 30}, // more room: not yet
		{6 * s, 7000, 0, 1920, 60},
		{7 * s, 5500, 0, 1920, 60}, // within the margin: stays
		{8 * s, 300, 0, 1920, 60},  // a short dip is ignored
		{8*s + 200*time.Millisecond, 7000, 0, 1920, 60},
		{9 * s, 500, 0, 1920, 60},
		{10 * s, 500, 0, 1280, 15}, // a lasting one goes straight down
		{11 * s, 100, 0, 1280, 15},
		{12 * s, 100, 0, 640, 10},
	} {
		if r := l.pick(t0.Add(c.at), c.kbps, c.work); r.width != c.width || r.fps != c.fps {
			t.Errorf("step %d: %dx@%d, want %d@%d", i, r.width, r.fps, c.width, c.fps)
		}
	}
}

func TestLadderSlowCPUShrinksButStaysReadable(t *testing.T) {
	l, now := newLadder(), time.Unix(1000, 0)
	for range 5 {
		now = now.Add(time.Second)
		l.pick(now, 20000, 0)
	}
	var r rung
	for range 20 {
		now = now.Add(time.Second)
		r = l.pick(now, 20000, 60*time.Millisecond)
	}
	if r.width != 1280 {
		t.Fatalf("slow CPU: %+v", r)
	}
	for range 60 {
		now = now.Add(time.Second)
		r = l.pick(now, 20000, time.Millisecond)
	}
	if r.width != 1920 {
		t.Fatalf("never recovered: %+v", r)
	}
}

func TestRetune(t *testing.T) {
	for _, c := range []struct {
		applied, target int
		since           time.Duration
		want            int
		ok              bool
	}{
		{1000, 950, time.Second, 1000, false},
		{1000, 1050, time.Second, 1000, false},
		{1000, 500, 100 * time.Millisecond, 500, true},
		{1000, 500, 10 * time.Millisecond, 1000, false},
		{1000, 3000, 200 * time.Millisecond, 1000, false},
		{1000, 3000, time.Second, 1250, true},
		{1000, 1100, time.Second, 1100, true},
	} {
		if got, ok := retune(c.applied, c.target, c.since); got != c.want || ok != c.ok {
			t.Errorf("%+v: got %d %v", c, got, ok)
		}
	}
}

func TestVideoSize(t *testing.T) {
	for _, c := range [][5]int{
		{1920, 1080, 1920, 1920, 1080}, {1366, 768, 1920, 1366, 768}, {1920, 1200, 1280, 1280, 800},
		{1920, 1080, 1280, 1280, 720}, {1920, 1080, 1600, 1600, 896}, {2560, 1440, 1920, 1920, 1088},
		{3440, 1440, 960, 960, 400}, {1080, 1920, 640, 640, 1136},
	} {
		if w, h := videoSize(c[0], c[1], c[2]); w != c[3] || h != c[4] {
			t.Errorf("videoSize(%d,%d,%d) = %d,%d", c[0], c[1], c[2], w, h)
		}
	}
}

func TestPacerHoldsBackOnASlowLink(t *testing.T) {
	var p pacer
	now := time.Unix(1000, 0)
	if p.busy(now, 400) {
		t.Fatal("busy at the start")
	}
	p.sent(50_000) // a keyframe: one second of a 400 kbps link
	if !p.busy(now.Add(500*time.Millisecond), 400) {
		t.Fatal("did not wait for the keyframe")
	}
	if p.busy(now.Add(time.Second), 400) {
		t.Fatal("still busy after it drained")
	}
}
