package link

import (
	"sync/atomic"
	"testing"
	"time"

	"rap/internal/netsim"
)

// drive sends 30 fps for dur, each frame the share of the estimate that fill allows (0 = 400 bytes).
func drive(t *testing.T, c *Conn, dur time.Duration, fill float64) {
	t.Helper()
	tick := time.NewTicker(time.Second / 30)
	defer tick.Stop()
	for end := time.Now().Add(dur); time.Now().Before(end); {
		<-tick.C
		if err := c.SendFrame(fakeFrame(0, max(400, int(float64(c.Kbps())*fill*1000/8/30)), c.WantKeyFrame()), time.Second/30); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRateFollowsTheLink(t *testing.T) {
	if testing.Short() {
		t.Skip("speed depends on the PC")
	}
	const ms = time.Millisecond
	for _, c := range []struct {
		name string
		link netsim.Conditions
		kbps int
	}{
		{"near", netsim.Conditions{Delay: 1 * ms, Kbps: 100000}, MaxKbps},
		{"far", netsim.Conditions{Delay: 60 * ms, Kbps: 10000}, 10000},
		{"far 2% loss", netsim.Conditions{Delay: 60 * ms, Kbps: 10000, Loss: .02}, 10000},
		{"slow", netsim.Conditions{Delay: 30 * ms, Kbps: 1500}, 1500},
		{"very slow", netsim.Conditions{Delay: 40 * ms, Kbps: 500}, 500},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			l := netsim.New(c.link)
			defer l.Close()
			var frames atomic.Int32
			vh := quiet
			vh.Frame = func([]byte) { frames.Add(1) }
			h, v := connect(l, 7, pw, pw, NewLimiter(), free, quiet, vh)
			if h.err != nil || v.err != nil {
				t.Fatal(h.err, v.err)
			}
			defer h.c.Close()
			defer v.c.Close()
			drive(t, h.c, 4*time.Second, .85)
			early := h.c.Kbps()
			frames.Store(0)
			sum, n := 0, 0
			for range 8 {
				drive(t, h.c, time.Second, .85)
				sum, n = sum+h.c.Kbps(), n+1
			}
			full, fps := sum/n, float64(frames.Load())/8
			drive(t, h.c, 4*time.Second, 0)
			idle := h.c.Kbps()
			t.Logf("after 4 s %d, average %d of %d kbps at %.1f fps, after 4 s of quiet %d, rtt %v", early, full, c.kbps, fps, idle, h.c.RTT().Round(ms))
			if full < c.kbps*11/20 || full > c.kbps*13/10 || fps < 25 {
				t.Errorf("estimate %d, link %d kbps, %.1f fps", full, c.kbps, fps)
			}
			if idle < full*7/10 {
				t.Errorf("fell from %d to %d on a quiet screen", full, idle)
			}
			if c.name != "near" {
				return
			}
			c.link.Kbps = 3000
			l.Set(c.link)
			frames.Store(0)
			drive(t, h.c, 6*time.Second, .85)
			t.Logf("link cut to 3000: estimate %d, %.1f fps", h.c.Kbps(), float64(frames.Load())/6)
			if k := h.c.Kbps(); k > 3900 || k < 1500 || frames.Load() < 6*10 {
				t.Errorf("did not adapt: %d kbps", k)
			}
		})
	}
}
