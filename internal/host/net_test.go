package host

import (
	"context"
	"image"
	"math/rand/v2"
	"net"
	"slices"
	"sync"
	"testing"
	"time"

	"rap/internal/capture"
	"rap/internal/h264"
	"rap/internal/link"
	"rap/internal/netsim"
	"rap/internal/protocol"
)

// source is a moving 1080p screen: a scrolling block of busy detail, a sliding box, and the frame
// number painted as black and white squares so the far end can tell how old a picture is.
type source struct {
	mu    sync.Mutex
	img   *image.RGBA
	noise []byte
	n     int
	next  time.Time
	born  map[int]time.Time
}

const srcW, srcH = 1920, 1080

func newSource() *source {
	s := &source{img: image.NewRGBA(image.Rect(0, 0, srcW, srcH)), noise: make([]byte, 4*640*1200), born: map[int]time.Time{}}
	for y := range srcH {
		for x := range srcW {
			copy(s.img.Pix[y*s.img.Stride+4*x:], []byte{byte(x / 8), byte(y / 5), 90, 255})
		}
	}
	for y := 0; y < 1200; y += 4 { // 4x4 cells: about as hard to encode as text
		for x := 0; x < 640; x += 4 {
			v := byte(rand.IntN(2) * 255)
			for i := range 16 {
				copy(s.noise[4*((y+i/4)*640+x+i%4):], []byte{v, v, v, 255})
			}
		}
	}
	return s
}

func (s *source) fill(x, y, w, h int, v byte) {
	for row := y; row < y+h; row++ {
		p := s.img.Pix[row*s.img.Stride+4*x:][:4*w]
		for i := range p {
			p[i] = v
		}
	}
}

func (s *source) grab() (*image.RGBA, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	if now.Before(s.next) {
		return s.img, false, nil
	}
	s.next = now.Add(time.Second/60 - time.Millisecond)
	s.n++
	for y := range 600 { // scroll
		row := (y + s.n*4) % 1200
		copy(s.img.Pix[(y+300)*s.img.Stride+4*200:], s.noise[4*640*row:4*640*(row+1)])
	}
	s.fill(900, 700, 960, 200, 40)
	s.fill(900+s.n*12%760, 700, 200, 200, 220)
	for bit := range 16 {
		s.fill(bit*srcW/20, 0, srcW/20, srcH/12, byte(s.n>>bit&1)*255)
	}
	s.born[s.n] = now
	return s.img, true, nil
}

func (s *source) age(dec *image.RGBA) (time.Duration, bool) {
	n := 0
	for bit := range 16 {
		x, y := (2*bit+1)*dec.Rect.Dx()/40, dec.Rect.Dy()/24
		if dec.Pix[y*dec.Stride+4*x] > 128 {
			n |= 1 << bit
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.born[n]
	return time.Since(t), ok
}

// spsSize reads the coded size from the baseline SPS in au, as a viewer has to after a size change.
func spsSize(au []byte) (w, h int, ok bool) {
	for i := 0; i+4 < len(au); i++ {
		if au[i] != 0 || au[i+1] != 0 || au[i+2] != 1 || au[i+3]&0x1f != 7 {
			continue
		}
		var rbsp []byte
		for j := i + 4; j < len(au) && len(rbsp) < 64; j++ {
			if j >= i+6 && au[j] == 3 && au[j-1] == 0 && au[j-2] == 0 {
				continue
			}
			rbsp = append(rbsp, au[j])
		}
		pos := 0
		bit := func() int {
			if pos/8 >= len(rbsp) {
				return 1
			}
			b := int(rbsp[pos/8]>>(7-pos%8)) & 1
			pos++
			return b
		}
		bits := func(n int) (v int) {
			for range n {
				v = v<<1 | bit()
			}
			return
		}
		ue := func() int {
			z := 0
			for bit() == 0 && z < 31 {
				z++
			}
			return 1<<z - 1 + bits(z)
		}
		profile := bits(8)
		bits(16)
		ue()
		if profile >= 100 {
			return 0, 0, false // high profiles carry more fields; this encoder is baseline
		}
		ue() // log2_max_frame_num
		switch ue() {
		case 0:
			ue()
		case 1:
			bit()
			ue()
			ue()
			for range ue() {
				ue()
			}
		}
		ue() // reference frames
		bit()
		return 16 * (ue() + 1), 16 * (ue() + 1), true
	}
	return 0, 0, false
}

func TestOverBadLinks(t *testing.T) {
	if testing.Short() || !h264.Available() {
		t.Skip("slow, and needs the codec")
	}
	const ms = time.Millisecond
	for i, c := range []struct {
		name   string
		link   netsim.Conditions
		minFPS float64
		p95    time.Duration
	}{
		{"20 Mbps, 100 ms rtt, 2% loss", netsim.Conditions{Delay: 50 * ms, Loss: .02, Kbps: 20000}, 30, 500 * ms},
		{"1.5 Mbps, 60 ms rtt", netsim.Conditions{Delay: 30 * ms, Kbps: 1500}, 0, 0}, // no target: reported only
		{"400 kbps, 60 ms rtt", netsim.Conditions{Delay: 30 * ms, Kbps: 400}, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			l := netsim.New(c.link)
			defer l.Close()
			port := uint16(10 + i)
			src := newSource()
			h := New(t.Logf)
			h.grab, h.newClip = src.grab, noClip
			h.pointer = func() (capture.PointerState, error) { return capture.PointerState{}, nil }

			dec, err := h264.NewDecoder()
			if err != nil {
				t.Fatal(err)
			}
			defer dec.Close()
			var mu sync.Mutex
			var pic image.RGBA
			var ages []time.Duration
			var last, begin time.Time
			var freeze, first time.Duration
			var w, ht, errs, unread int
			var viewer *link.Conn
			const warm, run = 5 * time.Second, 15 * time.Second
			onFrame := func(au []byte) {
				mu.Lock()
				defer mu.Unlock()
				if sw, sh, ok := spsSize(au); ok {
					w, ht = sw, sh
					if w == srcW && ht == (srcH+15)&^15 {
						ht = srcH
					}
				}
				ok, err := dec.DecodeTo(&pic, au, w, ht)
				if err != nil {
					errs++
					if viewer != nil {
						viewer.NeedKeyFrame()
					}
				}
				if !ok {
					return
				}
				age, known := src.age(&pic)
				now := time.Now()
				if first == 0 {
					first = now.Sub(begin)
				}
				if now.Sub(begin) > warm && now.Sub(begin) > first {
					if !known {
						unread++
					} else {
						ages = append(ages, age)
					}
					freeze = max(freeze, now.Sub(last))
				}
				last = now
			}

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			ln, err := l.A.Listen(port)
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			accepted := make(chan *link.Conn, 1)
			go func() {
				sig, err := ln.Accept()
				if err == nil {
					var hc *link.Conn
					hc, err = link.Accept(ctx, sig, func() (net.PacketConn, error) { return l.A.ListenPacket(port) },
						"123456789", "abcd-efgh", link.NewLimiter(), func() error { return nil }, h.Handlers())
					accepted <- hc
				}
				if err != nil {
					t.Error(err)
					cancel()
				}
			}()
			sig, err := l.B.Dial(ctx, l.A, port)
			if err != nil {
				t.Fatal(err)
			}
			sock, err := l.B.ListenPacket(port)
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			begin, last = time.Now(), time.Now()
			mu.Unlock()
			v, err := link.Dial(ctx, sig, sock, "123456789", "abcd-efgh", link.Handlers{Msg: func(protocol.Msg) {}, Frame: onFrame})
			if err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			viewer = v
			mu.Unlock()
			hc := <-accepted
			done := make(chan struct{})
			go func() { h.Run(hc); close(done) }()
			time.Sleep(run)
			v.Close()
			hc.Close()
			<-done

			mu.Lock()
			defer mu.Unlock()
			if len(ages) == 0 {
				t.Fatal("no pictures arrived")
			}
			freeze = max(freeze, time.Since(last)-100*ms)
			slices.Sort(ages)
			fps := float64(len(ages)) / last.Sub(begin.Add(warm)).Seconds()
			p50, p95 := ages[len(ages)/2], ages[len(ages)*95/100]
			t.Logf("RESULT %s: first picture %v, then %.1f fps, latency p50 %v p95 %v, longest freeze %v, %dx%d at the end, %d decode errors, %d unread",
				c.name, first.Round(ms), fps, p50.Round(ms), p95.Round(ms), freeze.Round(ms), w, ht, errs, unread)
			if c.minFPS > 0 && (fps < c.minFPS || p95 > c.p95) {
				t.Errorf("want at least %.0f fps and p95 under %v", c.minFPS, c.p95)
			}
		})
	}
}
