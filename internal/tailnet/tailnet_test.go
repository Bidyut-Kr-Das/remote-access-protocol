package tailnet

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"tailscale.com/net/netns"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"

	"rap/internal/link"
	"rap/internal/protocol"
)

const idA, idB = "111222333", "444555666"

func control(t *testing.T) *testcontrol.Server {
	netns.SetEnabled(false)
	t.Cleanup(func() { netns.SetEnabled(true) })
	c := &testcontrol.Server{DERPMap: integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"),
		AllNodesSameUser: true, AllOnline: true, Logf: logger.Discard}
	c.HTTPTestServer = httptest.NewUnstartedServer(c)
	c.HTTPTestServer.Start()
	t.Cleanup(c.HTTPTestServer.Close)
	return c
}

func node(t *testing.T, c *testcontrol.Server, id string, open func(string)) *Node {
	n, err := start(&tsnet.Server{Dir: t.TempDir(), ControlURL: c.HTTPTestServer.URL}, id, open, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.Close() })
	return n
}

func await(t *testing.T, n *Node, want State) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if n.Status().State == want {
			return
		}
	}
	t.Fatalf("state is %v, want %v", n.Status().State, want)
}

func dial(t *testing.T, n *Node, id string) net.Conn {
	t.Helper()
	var err error
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		var c net.Conn
		if c, err = n.Dial(context.Background(), id); err == nil {
			return c
		}
	}
	t.Fatal(err)
	return nil
}

// TestSession runs a whole streaming session over two embedded Tailscale nodes.
func TestSession(t *testing.T) {
	c := control(t)
	a, b := node(t, c, idA, nil), node(t, c, idB, nil)
	await(t, a, Connected)
	await(t, b, Connected)
	ln, err := a.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// A service on this PC must not be reachable through Tailscale.
	other, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	keys := make(chan protocol.Msg, 100)
	type res struct {
		c   *link.Conn
		err error
	}
	host := make(chan res, 1)
	go func() {
		sig, err := ln.Accept()
		if err != nil {
			host <- res{nil, err}
			return
		}
		if id, _, err := a.Who(ctx, sig.RemoteAddr()); err != nil || id != idB {
			t.Errorf("caller is %q, %v", id, err)
		}
		c, err := link.Accept(ctx, sig, a.Packets, idA, "pw", link.NewLimiter(), func() error { return nil },
			link.Handlers{Msg: func(m protocol.Msg) { keys <- m }})
		host <- res{c, err}
	}()
	sig := dial(t, b, idA)
	sock, err := b.Packets()
	if err != nil {
		t.Fatal(err)
	}
	frames := make(chan []byte, 1000)
	start := time.Now()
	v, err := link.Dial(ctx, sig, sock, idA, "pw", link.Handlers{Msg: func(protocol.Msg) {}, Frame: func(f []byte) { frames <- f }})
	h := <-host
	if err != nil || h.err != nil {
		t.Fatal(err, h.err)
	}
	defer v.Close()
	defer h.c.Close()
	t.Logf("session up in %v, %s", time.Since(start).Round(time.Millisecond), b.Path(ctx, sig.RemoteAddr()))

	aip, aip6 := a.ts.TailscaleIPs()
	_, port, _ := net.SplitHostPort(other.Addr().String())
	short, done := context.WithTimeout(ctx, 2*time.Second)
	if x, err := b.ts.Dial(short, "tcp", net.JoinHostPort(aip.String(), port)); err == nil {
		x.Close()
		t.Error("another local service is reachable through Tailscale")
	}
	done()
	short, done = context.WithTimeout(ctx, 2*time.Second)
	if x, err := b.ts.Dial(short, "tcp", net.JoinHostPort(aip6.String(), strconv.Itoa(Port))); err == nil {
		x.Close()
		t.Error("reachable over IPv6 too: a caller would get twice the tries")
	}
	done()

	head := []byte("\x00\x00\x00\x01\x67sps\x00\x00\x00\x01\x68pps\x00\x00\x00\x01\x65")
	const n = 150
	tick := time.NewTicker(time.Second / 30)
	defer tick.Stop()
	for i := range n {
		<-tick.C
		frame := append(bytes.Clone(head), bytes.Repeat([]byte{0xAA}, h.c.Kbps()*1000/8/30*85/100)...)
		if err := h.c.SendFrame(frame, time.Second/30); err != nil {
			t.Fatal(err)
		}
		if i%10 == 0 {
			v.Send(protocol.Key{VK: 0x41, Down: true})
		}
	}
	time.Sleep(500 * time.Millisecond)
	if len(frames) < n-2 || len(keys) != n/10 {
		t.Errorf("%d of %d frames and %d of %d keys arrived", len(frames), n, len(keys), n/10)
	}
	t.Logf("%d of %d frames, rtt %v, estimate %d kbps", len(frames), n, v.RTT(), h.c.Kbps())

	if _, err := b.Dial(ctx, "999999999"); !errors.Is(err, ErrOffline) {
		t.Errorf("unknown ID: %v", err)
	}
}

func TestStrangersAreRefused(t *testing.T) {
	c := control(t)
	c.AllNodesSameUser = false
	a, b := node(t, c, idA, nil), node(t, c, idB, nil)
	await(t, a, Connected)
	await(t, b, Connected)
	if _, err := b.Dial(context.Background(), idA); !errors.Is(err, ErrOffline) {
		t.Errorf("dialled a PC of another account: %v", err)
	}
	ln, err := a.Listen()
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	aip, _ := a.ts.TailscaleIPs()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	go b.ts.Dial(ctx, "tcp", net.JoinHostPort(aip.String(), "7733"))
	sig, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := a.Who(ctx, sig.RemoteAddr()); !errors.Is(err, ErrStranger) {
		t.Errorf("stranger got %v", err)
	}
}

func TestSignInAndOut(t *testing.T) {
	c := control(t)
	c.RequireAuth = true
	n := node(t, c, idA, func(string) { t.Error("opened a page that is not https") })
	await(t, n, SignedOut)
	signIn := func() {
		t.Helper()
		if err := n.SignIn(context.Background()); err != nil {
			t.Fatal(err)
		}
		await(t, n, SigningIn)
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
			n.mu.Lock()
			u := n.lastURL
			n.mu.Unlock()
			if u != "" && c.CompleteAuth(u) {
				break
			}
			if time.Now().After(end) {
				t.Fatal("no sign-in link")
			}
		}
		await(t, n, Connected)
		if n.Status().Account == "" {
			t.Error("no account name")
		}
	}
	signIn()
	if err := n.SignOut(context.Background()); err != nil {
		t.Fatal(err)
	}
	await(t, n, SignedOut)
	signIn()
	s, err := n.lc.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(s.Self.DNSName, prefix+idA) && s.Self.HostName != prefix+idA {
		t.Errorf("after signing in again this PC is called %q", s.Self.HostName)
	}
}

func TestID(t *testing.T) {
	for in, want := range map[string]string{"rap-123456789": "123456789", "RAP-123456789": "123456789", "rap-12345678": "", "rap-12345678x": "", "pc": ""} {
		if got := idOf(in); got != want {
			t.Errorf("idOf(%q) = %q", in, got)
		}
	}
}
