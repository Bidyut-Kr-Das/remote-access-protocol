package link

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rap/internal/netsim"
	"rap/internal/protocol"
)

const id, pw = "123456789", "abcd-efgh"

type side struct {
	c   *Conn
	err error
}

// connect runs both ends of a handshake over l.
func connect(l *netsim.Link, port uint16, hostPW, viewerPW string, lim *Limiter, claim func() error, hh, vh Handlers) (h, v side) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ln, err := l.A.Listen(port)
	if err != nil {
		return side{err: err}, side{err: err}
	}
	defer ln.Close()
	done := make(chan side, 1)
	go func() {
		sig, err := ln.Accept()
		if err != nil {
			done <- side{err: err}
			return
		}
		c, err := Accept(ctx, sig, func() (net.PacketConn, error) { return l.A.ListenPacket(port) }, id, hostPW, lim, claim, hh)
		done <- side{c, err}
	}()
	sig, err := l.B.Dial(ctx, l.A, port)
	if err != nil {
		ln.Close() // nobody is coming
		return <-done, side{err: err}
	}
	sock, err := l.B.ListenPacket(port)
	if err != nil {
		sig.Close()
		return <-done, side{err: err}
	}
	v.c, v.err = Dial(ctx, sig, sock, id, viewerPW, vh)
	return <-done, v
}

func free() error { return nil }

var quiet = Handlers{Msg: func(protocol.Msg) {}, Frame: func([]byte) {}}

// fakeFrame is an access unit of about n bytes that carries its number and send time.
func fakeFrame(num, n int, key bool) []byte {
	stamp := hex.EncodeToString(fmt.Appendf(nil, "%d %d", num, time.Now().UnixNano()))
	typ := byte(0x41)
	var b []byte
	if key {
		b, typ = []byte("\x00\x00\x00\x01\x67sps\x00\x00\x00\x01\x68pps"), 0x65
	}
	b = append(b, 0, 0, 0, 1, typ)
	b = append(append(b, stamp...), '|')
	return append(b, bytes.Repeat([]byte{0xAA}, n)...)
}

func parseFrame(au []byte) (num int, age time.Duration, key bool, err error) {
	i := bytes.LastIndex(au, []byte{0, 0, 1})
	if i < 0 || i+4 > len(au) {
		return 0, 0, false, errors.New("no NAL")
	}
	stamp, _, _ := bytes.Cut(au[i+4:], []byte("|"))
	raw, err := hex.DecodeString(string(stamp))
	if err != nil {
		return 0, 0, false, err
	}
	var at int64
	_, err = fmt.Sscan(string(raw), &num, &at)
	return num, time.Since(time.Unix(0, at)), au[i+3]&31 == 5, err
}

func pct(d []time.Duration, p float64) time.Duration {
	if len(d) == 0 {
		return time.Hour
	}
	d = slices.Clone(d)
	slices.Sort(d)
	return d[int(p*float64(len(d)-1))].Round(time.Millisecond)
}

// TestStream sends 30 fps at the estimated rate and types at the same time, as a real session does.
func TestStream(t *testing.T) {
	if testing.Short() {
		t.Skip("speed depends on the PC")
	}
	const ms, fps, dur = time.Millisecond, 30, 15 * time.Second
	for _, c := range []struct {
		name           string
		link           netsim.Conditions
		fps            float64
		p95, gap, keys time.Duration
	}{
		{"good", netsim.Conditions{Delay: 10 * ms, Kbps: 50000}, 29, 60 * ms, 150 * ms, 40 * ms},
		{"relay 100ms rtt 2% loss", netsim.Conditions{Delay: 50 * ms, Loss: .02, Kbps: 20000}, 28, 350 * ms, 700 * ms, 400 * ms},
		{"200ms rtt 2% loss", netsim.Conditions{Delay: 100 * ms, Loss: .02, Kbps: 20000}, 28, 600 * ms, 1000 * ms, 800 * ms},
		{"1.5 Mbps", netsim.Conditions{Delay: 30 * ms, Kbps: 1500}, 26, 350 * ms, 700 * ms, 350 * ms},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			l := netsim.New(c.link)
			defer l.Close()
			var mu sync.Mutex
			var ages, keys []time.Duration
			var last time.Time
			var gap, gapAt time.Duration
			begin := time.Now()
			next, bad := -1, 0
			sent := map[uint16]time.Time{}
			var order []uint16
			hh := Handlers{Msg: func(m protocol.Msg) {
				if k, ok := m.(protocol.Key); ok {
					mu.Lock()
					keys = append(keys, time.Since(sent[k.VK]))
					order = append(order, k.VK)
					mu.Unlock()
				}
			}}
			vh := Handlers{Msg: func(protocol.Msg) {}, Frame: func(au []byte) {
				n, age, key, err := parseFrame(au)
				mu.Lock()
				defer mu.Unlock()
				if err != nil || (n != next && !key) {
					bad++
				}
				next = n + 1
				ages = append(ages, age)
				if !last.IsZero() {
					if g := time.Since(last); g > gap {
						gap, gapAt = g, last.Sub(begin)
					}
				}
				last = time.Now()
			}}
			h, v := connect(l, 7, pw, pw, NewLimiter(), free, hh, vh)
			if h.err != nil || v.err != nil {
				t.Fatal(h.err, v.err)
			}
			defer h.c.Close()
			defer v.c.Close()
			stop := time.After(dur)
			tick := time.NewTicker(time.Second / fps)
			defer tick.Stop()
			kfs := 0
		loop:
			for n := 0; ; n++ {
				select {
				case <-stop:
					break loop
				case <-tick.C:
				}
				size, key := h.c.Kbps()*1000/8/fps*85/100, n == 0 || h.c.WantKeyFrame()
				if key {
					size, kfs = size*3, kfs+1
				}
				if err := h.c.SendFrame(fakeFrame(n, size, key), time.Second/fps); err != nil {
					t.Fatal(err)
				}
				if n%3 == 0 {
					vk := uint16(1 + n/3)
					mu.Lock()
					sent[vk] = time.Now()
					mu.Unlock()
					if err := v.c.Send(protocol.Key{VK: vk, Down: true}); err != nil {
						t.Fatal(err)
					}
				}
			}
			time.Sleep(time.Second)
			mu.Lock()
			defer mu.Unlock()
			got := float64(len(ages)) / dur.Seconds()
			t.Logf("%.1f fps, frame p50 %v p95 %v, longest gap %v (at %v), key p50 %v p95 %v, %d keyframes, %d kbps, rtt %v",
				got, pct(ages, .5), pct(ages, .95), gap.Round(ms), gapAt.Round(ms), pct(keys, .5), pct(keys, .95), kfs, h.c.Kbps(), v.c.RTT().Round(ms))
			if bad > 0 {
				t.Errorf("%d frames arrived damaged or out of order", bad)
			}
			if !slices.IsSorted(order) || len(order) != len(sent) {
				t.Errorf("%d of %d keys arrived, in order: %v", len(order), len(sent), slices.IsSorted(order))
			}
			if got < c.fps || pct(ages, .95) > c.p95 || gap > c.gap || pct(keys, .95) > c.keys {
				t.Errorf("too slow: want %v fps, p95 %v, gap %v, key p95 %v", c.fps, c.p95, c.gap, c.keys)
			}
		})
	}
}

func TestCutIsNoticedAndRedialWorks(t *testing.T) {
	t.Parallel()
	l := netsim.New(netsim.Conditions{Delay: 20 * time.Millisecond})
	defer l.Close()
	h, v := connect(l, 7, pw, pw, NewLimiter(), free, quiet, quiet)
	if h.err != nil || v.err != nil {
		t.Fatal(h.err, v.err)
	}
	l.Cut(true)
	start := time.Now()
	for _, c := range []*Conn{h.c, v.c} {
		select {
		case <-c.Done():
		case <-time.After(10 * time.Second):
			t.Fatal("cut link not noticed")
		}
		if !errors.Is(c.Err(), ErrLost) {
			t.Error(c.Err())
		}
	}
	t.Logf("cut noticed after %v", time.Since(start).Round(time.Millisecond))
	l.Cut(false)
	start = time.Now()
	h, v = connect(l, 8, pw, pw, NewLimiter(), free, quiet, quiet)
	if h.err != nil || v.err != nil {
		t.Fatal(h.err, v.err)
	}
	t.Logf("reconnected in %v", time.Since(start).Round(time.Millisecond))
	h.c.Close()
	v.c.Close()
}

func TestOnlyViewersSendInput(t *testing.T) {
	t.Parallel()
	l := netsim.New(netsim.Conditions{})
	defer l.Close()
	atHost, atViewer := make(chan protocol.Msg, 10), make(chan protocol.Msg, 10)
	h, v := connect(l, 7, pw, pw, NewLimiter(), free, Handlers{Msg: func(m protocol.Msg) { atHost <- m }},
		Handlers{Msg: func(m protocol.Msg) { atViewer <- m }, Frame: func([]byte) {}})
	if h.err != nil || v.err != nil {
		t.Fatal(h.err, v.err)
	}
	defer h.c.Close()
	defer v.c.Close()
	h.c.Send(protocol.Key{VK: 65, Down: true})
	h.c.Send(protocol.Screen{W: 1, H: 1})
	v.c.Send(protocol.Screen{W: 2, H: 2})
	v.c.Send(protocol.Key{VK: 66, Down: true})
	if m := <-atViewer; m != (protocol.Screen{W: 1, H: 1}) {
		t.Errorf("viewer took %#v", m)
	}
	if m := <-atHost; m != (protocol.Key{VK: 66, Down: true}) {
		t.Errorf("host took %#v", m)
	}
}

func TestRefusals(t *testing.T) {
	t.Parallel()
	l := netsim.New(netsim.Conditions{})
	defer l.Close()
	lim := NewLimiter()
	port := uint16(100)
	try := func(viewerPW string, claim func() error) (host, viewer error) {
		port++
		h, v := connect(l, port, pw, viewerPW, lim, claim, quiet, quiet)
		if v.c != nil {
			v.c.Close()
		}
		if h.c != nil {
			h.c.Close()
		}
		return h.err, v.err
	}
	busy := func() error { return ErrBusy }
	if h, v := try(pw, busy); !errors.Is(h, ErrBusy) || !errors.Is(v, ErrBusy) {
		t.Errorf("busy: host %v, viewer %v", h, v)
	}
	for range 2 * maxTries { // a line that drops mid-handshake is not a guess
		c, peer := net.Pipe()
		go func() { c.Write([]byte(hello + "\x00\x30half")); c.Close() }()
		if err := authHost(peer, id, pw, l.B.Addr.String(), lim, nil); err == nil {
			t.Error("half a handshake passed")
		}
	}
	claimed := false
	for range maxTries {
		if h, v := try("wrong", func() error { claimed = true; return nil }); !errors.Is(h, ErrWrongPassword) || !errors.Is(v, ErrWrongPassword) {
			t.Errorf("wrong password: host %v, viewer %v", h, v)
		}
	}
	if claimed {
		t.Error("a wrong password reached claim")
	}
	if h, v := try(pw, free); !errors.Is(h, ErrLocked) || !errors.Is(v, ErrLocked) {
		t.Errorf("locked: host %v, viewer %v", h, v)
	}
}

// TestTampering changes one byte of each handshake message in turn; none may end in a session.
func TestTampering(t *testing.T) {
	for _, fromViewer := range []bool{true, false} {
		for at := 0; at < 160; at++ {
			vc, hc := net.Pipe()
			a, b := net.Conn(vc), net.Conn(hc)
			if fromViewer {
				a = &flip{Conn: vc, at: at}
			} else {
				b = &flip{Conn: hc, at: at}
			}
			for _, c := range []net.Conn{vc, hc} {
				c.SetDeadline(time.Now().Add(300 * time.Millisecond))
			}
			decided := make(chan bool, 1)
			go func() {
				ran := false
				authHost(b, id, pw, "p", NewLimiter(), func([]byte) ([]byte, error) { ran = true; return []byte("answer"), nil })
				hc.Close()
				decided <- ran
			}()
			_, err := authViewer(a, id, pw, bytes.Repeat([]byte("offer"), 10))
			vc.Close()
			ran := <-decided
			if err == nil && (ran || !fromViewer) && at < a2len(fromViewer) {
				t.Fatalf("byte %d changed (from viewer: %v) and the viewer still connected", at, fromViewer)
			}
			if fromViewer && ran && at < a2len(true) {
				t.Fatalf("byte %d changed and the host accepted the offer", at)
			}
		}
	}
}

// a2len is how many bytes each end sends in TestTampering.
func a2len(viewer bool) int {
	if viewer {
		return len(hello) + 2 + 48 + 2 + 32 + 50
	}
	return 2 + 1 + 32 + 2 + 1 + 32 + 6
}

type flip struct {
	net.Conn
	at, n int
}

func (f *flip) Write(b []byte) (int, error) {
	if i := f.at - f.n; i >= 0 && i < len(b) {
		b = slices.Clone(b)
		b[i] ^= 1
	}
	f.n += len(b)
	return f.Conn.Write(b)
}

func TestLimiter(t *testing.T) {
	now := time.Now()
	l := NewLimiter()
	l.now = func() time.Time { return now }
	for i := range maxTries {
		if !l.Try("a") {
			t.Fatal("locked after", i)
		}
	}
	if l.Try("a") {
		t.Error("not locked")
	}
	if !l.Try("b") {
		t.Error("b locked by a")
	}
	now = now.Add(lockout + time.Second)
	if !l.Try("a") {
		t.Error("still locked after the lockout")
	}
	for i := range maxTotal {
		l.Try(fmt.Sprint(i))
	}
	if l.Try("new") {
		t.Error("many devices together are not limited")
	}
	l.Undo("0")
	if !l.Try("0") {
		t.Error("an attempt taken back still counts")
	}
}

func FuzzAuthHost(f *testing.F) {
	f.Add([]byte(hello + "\x00\x30" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"))
	f.Add([]byte("GET / HTTP/1.1\r\n\r\n"))
	f.Fuzz(func(t *testing.T, in []byte) {
		rw := struct {
			*bytes.Reader
			*bytes.Buffer
		}{bytes.NewReader(in), &bytes.Buffer{}}
		err := authHost(readWriter{rw.Reader, rw.Buffer}, id, pw, "p", NewLimiter(), func([]byte) ([]byte, error) {
			t.Fatal("accepted garbage")
			return nil, nil
		})
		if err == nil {
			t.Fatal("no error")
		}
	})
}

type readWriter struct {
	r *bytes.Reader
	w *bytes.Buffer
}

func (x readWriter) Read(b []byte) (int, error)  { return x.r.Read(b) }
func (x readWriter) Write(b []byte) (int, error) { return x.w.Write(b) }

// TestClicksLandWhereAimed: on a bad link every click must follow its own position, and the pointer
// must end where it was last put.
func TestClicksLandWhereAimed(t *testing.T) {
	t.Parallel()
	l := netsim.New(netsim.Conditions{Delay: 20 * time.Millisecond})
	defer l.Close()
	var mu sync.Mutex
	var at protocol.MouseMove
	clicks := 0
	hh := Handlers{Msg: func(m protocol.Msg) {
		mu.Lock()
		defer mu.Unlock()
		switch m := m.(type) {
		case protocol.MouseMove:
			at = m
		case protocol.Button:
			if clicks++; int(at.X) != clicks*10 {
				t.Errorf("click %d landed at %d", clicks, at.X)
			}
		}
	}}
	h, v := connect(l, 7, pw, pw, NewLimiter(), free, hh, quiet)
	if h.err != nil || v.err != nil {
		t.Fatal(h.err, v.err)
	}
	defer h.c.Close()
	defer v.c.Close()
	l.Set(netsim.Conditions{Delay: 20 * time.Millisecond, Loss: .2}) // connecting is not what is tested
	for i := 1; i <= 50; i++ {
		for x := i*10 - 9; x <= i*10; x++ {
			v.c.Send(protocol.MouseMove{X: uint16(x)})
		}
		v.c.Send(protocol.Button{N: 1, Down: true})
		time.Sleep(20 * time.Millisecond)
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		mu.Lock()
		done := clicks == 50 && at.X == 500
		mu.Unlock()
		if done {
			return
		}
		if time.Now().After(end) {
			t.Fatalf("%d clicks, pointer at %d", clicks, at.X)
		}
	}
}

// TestKickIsFinal: a viewer that ignores the goodbye and fakes its delay gets nothing in any more.
func TestKickIsFinal(t *testing.T) {
	t.Parallel()
	l := netsim.New(netsim.Conditions{Delay: time.Millisecond})
	defer l.Close()
	var keys atomic.Int32
	h, v := connect(l, 7, pw, pw, NewLimiter(), free, Handlers{Msg: func(protocol.Msg) { keys.Add(1) }}, quiet)
	if h.err != nil || v.err != nil {
		t.Fatal(h.err, v.err)
	}
	defer v.c.Close()
	v.c.Send(protocol.Key{VK: 65, Down: true})
	for end := time.Now().Add(3 * time.Second); keys.Load() == 0 && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
	h.c.ending.Store(true)
	v.c.Send(protocol.Key{VK: 66, Down: true})
	time.Sleep(200 * time.Millisecond)
	if n := keys.Load(); n != 1 {
		t.Errorf("%d keys came in, want 1", n)
	}
	h.c.rtt.Store(int64(10 * time.Second))
	start := time.Now()
	h.c.End()
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Errorf("ending took %v", d)
	}
}
