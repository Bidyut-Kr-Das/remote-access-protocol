package app

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rap/internal/link"
	"rap/internal/netsim"
	"rap/internal/protocol"
	"rap/internal/tailnet"
	"rap/internal/ui"
)

const hostID = "111222333"

// simNet is a Network over a simulated link: the host is A, the viewer B.
type simNet struct {
	l        *netsim.Link
	me, peer *netsim.Host
	mu       sync.Mutex
	port     uint16
	out      bool
}

func (n *simNet) Status() tailnet.Status       { return tailnet.Status{State: tailnet.Connected} }
func (n *simNet) SignIn(context.Context) error { return nil }
func (n *simNet) SignOut(context.Context) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.out = true
	return nil
}
func (n *simNet) Listen() (net.Listener, error) { return n.me.Listen(7733) }
func (n *simNet) Packets() (net.PacketConn, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.port++
	return n.me.ListenPacket(20000 + n.port)
}
func (n *simNet) Who(context.Context, net.Addr) (string, string, error) {
	return "444555666", "pc", nil
}
func (n *simNet) Path(context.Context, net.Addr) string { return "simulated" }
func (n *simNet) Dial(ctx context.Context, id string) (net.Conn, error) {
	if id != hostID {
		return nil, tailnet.ErrOffline
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	c, err := n.me.Dial(ctx, n.peer, 7733)
	if err != nil {
		return nil, errors.Join(tailnet.ErrOffline, err)
	}
	return c, nil
}

// fakeSharer sends numbered frames and records input.
type fakeSharer struct{ keys chan protocol.Msg }

func (s fakeSharer) Handlers() link.Handlers {
	return link.Handlers{Msg: func(m protocol.Msg) { s.keys <- m }}
}
func (s fakeSharer) Run(c *link.Conn) error {
	t := time.NewTicker(20 * time.Millisecond)
	defer t.Stop()
	for first := true; ; first = false {
		select {
		case <-c.Done():
			return c.Err()
		case <-t.C:
			au := []byte("\x00\x00\x00\x01\x41frame")
			if first || c.WantKeyFrame() {
				au = []byte("\x00\x00\x00\x01\x67sps\x00\x00\x00\x01\x68pps\x00\x00\x00\x01\x65key")
			}
			c.SendFrame(au, 20*time.Millisecond)
		}
	}
}

type fakeWindow struct {
	frames chan []byte
	up     chan bool
	msgs   chan protocol.Msg
	kf     chan struct{}
	done   chan struct{}
	once   sync.Once
}

func (w *fakeWindow) Frame(au []byte) {
	select {
	case w.frames <- au:
	default:
	}
}
func (w *fakeWindow) Send(protocol.Msg)             {}
func (w *fakeWindow) SetConnected(up bool)          { w.up <- up }
func (w *fakeWindow) SetDelay(time.Duration)        {}
func (w *fakeWindow) Msgs() <-chan protocol.Msg     { return w.msgs }
func (w *fakeWindow) NeedKeyFrame() <-chan struct{} { return w.kf }
func (w *fakeWindow) Done() <-chan struct{}         { return w.done }
func (w *fakeWindow) Close()                        { w.once.Do(func() { close(w.done) }) }

type rig struct {
	t            *testing.T
	l            *netsim.Link
	host, viewer *App
	hostNet      *simNet
	keys         chan protocol.Msg
	wins         chan *fakeWindow
	shown        chan bool
	notices      atomic.Int32
}

func newRig(t *testing.T) *rig {
	t.Parallel()
	r := &rig{t: t, l: netsim.New(netsim.Conditions{Delay: 10 * time.Millisecond}), keys: make(chan protocol.Msg, 1000),
		wins: make(chan *fakeWindow, 10), shown: make(chan bool, 100)}
	mk := func(me, peer *netsim.Host) (*App, *simNet) {
		s, err := Load(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if me == r.l.A {
			s.s.ID = hostID
		}
		n := &simNet{l: r.l, me: me, peer: peer}
		return New(s, Parts{Net: n, NewSharer: func() Sharer { return fakeSharer{r.keys} },
			Open: func(string) (Window, error) {
				w := &fakeWindow{frames: make(chan []byte, 10), up: make(chan bool, 100), msgs: make(chan protocol.Msg, 100), kf: make(chan struct{}), done: make(chan struct{})}
				r.wins <- w
				return w, nil
			},
			Show: func() { r.shown <- true }, Hide: func() { r.shown <- false }, Logf: t.Logf,
			Notify: func(string) { r.notices.Add(1) }}), n
	}
	r.host, r.hostNet = mk(r.l.A, r.l.B)
	r.viewer, _ = mk(r.l.B, r.l.A)
	t.Cleanup(func() { r.viewer.Close(); r.host.Close(); r.l.Close() })
	return r
}

func (r *rig) wait(what string, f func() bool) {
	r.t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if f() {
			return
		}
	}
	r.t.Fatalf("still waiting: %s (viewer %+v)", what, r.viewer.State())
}

func (r *rig) connect() *fakeWindow {
	r.t.Helper()
	r.viewer.Connect(hostID, r.host.State().Password)
	var w *fakeWindow
	select {
	case w = <-r.wins:
	case <-time.After(15 * time.Second):
		r.t.Fatalf("no window: %+v", r.viewer.State())
	}
	r.wait("viewer hidden", func() bool { return len(r.shown) > 0 && !<-r.shown })
	r.wait("host sees the viewer", func() bool { return r.host.State().Peer != nil })
	<-w.frames
	return w
}

func (r *rig) typed(w *fakeWindow, vk uint16) {
	r.t.Helper()
	w.msgs <- protocol.Key{VK: vk, Down: true}
	select {
	case m := <-r.keys:
		if m != (protocol.Key{VK: vk, Down: true}) {
			r.t.Errorf("host got %#v", m)
		}
	case <-time.After(5 * time.Second):
		r.t.Fatal("key did not arrive")
	}
}

func TestViewAndClose(t *testing.T) {
	r := newRig(t)
	w := r.connect()
	r.typed(w, 65)
	if s := r.viewer.State().Saved; len(s) != 1 || s[0].ID != hostID {
		t.Errorf("saved %v", s)
	}
	w.Close()
	r.wait("panel back", func() bool { return len(r.shown) > 0 && <-r.shown })
	start := time.Now()
	r.wait("host free", func() bool { return r.host.State().Peer == nil })
	if d := time.Since(start); d > time.Second {
		t.Errorf("host noticed after %v", d)
	}
	if s := r.viewer.State(); s.Phase != ui.Idle {
		t.Errorf("phase %v fault %v", s.Phase, s.Fault)
	}
	r.connect().Close()
}

func TestTidy(t *testing.T) {
	for _, in := range []string{"abcd-2345", "abcd2345", " ABCD 2345 ", "abcd-2345\r\n"} {
		if got := tidy(in); got != "abcd-2345" {
			t.Errorf("%q became %q", in, got)
		}
	}
	if tidy(" - ") != "" {
		t.Error("nothing typed must stay nothing")
	}
}

func TestTenSecondCut(t *testing.T) {
	r := newRig(t)
	w := r.connect()
	r.l.Cut(true)
	if <-w.up {
		t.Error("window told it is connected")
	}
	w.msgs <- protocol.Key{VK: 99, Down: true} // must be dropped
	time.Sleep(6 * time.Second)                // 10 s with the time it took to notice
	r.l.Cut(false)
	start := time.Now()
	if !<-w.up {
		t.Error("not reconnected")
	}
	t.Logf("back %v after the network", time.Since(start).Round(time.Millisecond))
	for len(w.frames) > 0 {
		<-w.frames
	}
	<-w.frames
	r.typed(w, 66)
	if n := r.notices.Load(); n != 1 {
		t.Errorf("%d notices, want one for the whole session", n)
	}
}

// A short cut on one side leaves the host with the old session; the same PC takes it over.
func TestTakesOverItsOwnSession(t *testing.T) {
	r := newRig(t)
	w := r.connect()
	r.host.mu.Lock()
	old := r.host.guest
	r.host.mu.Unlock()
	go w.Close()
	r.viewer.Cancel()
	r.wait("viewer done", func() bool { return r.viewer.State().Phase == ui.Idle })
	g := &guest{addr: old.addr, conn: old.conn, cancel: func() {}, gone: make(chan struct{})}
	r.host.mu.Lock()
	r.host.guest = g // as if the host never heard of the end
	r.host.mu.Unlock()
	r.typed(r.connect(), 67)

	r.host.mu.Lock()
	r.host.guest.addr = "10.9.9.9"
	r.host.mu.Unlock()
	if err := r.host.claim(&guest{addr: "10.0.0.2", password: r.host.State().Password}); !errors.Is(err, link.ErrBusy) {
		t.Errorf("another PC got in: %v", err)
	}
}

func TestCutWhileConnecting(t *testing.T) {
	r := newRig(t)
	r.l.Set(netsim.Conditions{Delay: 100 * time.Millisecond})
	r.viewer.Connect(hostID, r.host.State().Password)
	time.Sleep(350 * time.Millisecond)
	r.l.Cut(true)
	r.wait("failure", func() bool { return r.viewer.State().Phase == ui.Failed })
	if f := r.viewer.State().Fault; f != ui.ConnectFailed && f != ui.PCOffline {
		t.Errorf("fault %v", f)
	}
	r.l.Cut(false)
	r.wait("host free", func() bool { r.host.mu.Lock(); defer r.host.mu.Unlock(); return r.host.guest == nil })
	for len(r.wins) > 0 {
		<-r.wins
	}
	r.connect()
}

func TestFaults(t *testing.T) {
	r := newRig(t)
	fault := func(id, pw string, want ui.Fault) {
		t.Helper()
		r.viewer.Connect(id, pw)
		r.wait("fault", func() bool { return r.viewer.State().Phase == ui.Failed })
		if f := r.viewer.State().Fault; f != want {
			t.Errorf("fault %v, want %v", f, want)
		}
	}
	fault("999999999", "x", ui.PCOffline)
	fault(hostID, "wrong", ui.WrongPassword)
	if len(r.wins) > 0 {
		t.Error("a wrong password opened a window")
	}
	r.host.SetSharing(false)
	fault(hostID, r.host.State().Password, ui.PCOffline)
	r.host.SetSharing(true)
	r.connect()
}

func TestKickAndSharingOff(t *testing.T) {
	for name, end := range map[string]func(*rig){
		"kick":     func(r *rig) { r.host.Kick() },
		"off":      func(r *rig) { r.host.SetSharing(false) },
		"password": func(r *rig) { r.host.NewPassword() },
		"sign out": func(r *rig) { r.host.SignOut() },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			w := r.connect()
			end(r)
			select {
			case <-w.done:
			case <-time.After(3 * time.Second):
				t.Fatal("window still open")
			}
			r.wait("viewer idle", func() bool { return r.viewer.State().Phase == ui.Idle })
			if len(w.up) > 0 {
				t.Error("viewer tried to reconnect")
			}
			if name == "sign out" {
				r.wait("signed out", func() bool { r.hostNet.mu.Lock(); defer r.hostNet.mu.Unlock(); return r.hostNet.out })
			}
		})
	}
}

// One device must not take every place in the queue by connecting and saying nothing.
func TestSilentCallers(t *testing.T) {
	r := newRig(t)
	n := &simNet{l: r.l, me: r.l.B, peer: r.l.A}
	for i := range maxFromOne + 1 {
		var c net.Conn
		r.wait("host up", func() (ok bool) { c, _ = n.Dial(t.Context(), hostID); return c != nil })
		defer c.Close()
		c.SetReadDeadline(time.Now().Add(time.Second))
		_, err := c.Read(make([]byte, 1))
		var ne net.Error
		if hungUp := !errors.As(err, &ne) || !ne.Timeout(); hungUp != (i == maxFromOne) {
			t.Errorf("caller %d hung up on: %v (%v)", i, hungUp, err)
		}
	}
}

func TestSettings(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	s, err := loadSettings(path)
	if err != nil {
		t.Fatal(err)
	}
	if !tailnet.ValidID(s.ID) || len(s.password) != 9 {
		t.Fatalf("ID %q, password %q", s.ID, s.password)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), s.password) {
		t.Error("password is readable in the file")
	}
	again, err := loadSettings(path)
	if err != nil || again.ID != s.ID || again.password != s.password {
		t.Errorf("came back as %q %q, %v", again.ID, again.password, err)
	}
	old := s.password
	if err := s.newPassword(); err != nil || s.password == old {
		t.Error("password did not change", err)
	}
	os.WriteFile(path, []byte("{broken"), 0o600)
	if s, err := loadSettings(path); err != nil || !tailnet.ValidID(s.ID) {
		t.Error("broken file:", err)
	}
}

func TestSavedPCs(t *testing.T) {
	ids := func(l []ui.Saved) (s string) {
		for _, p := range l {
			s += p.ID + p.Name + " "
		}
		return s
	}
	var l []ui.Saved
	for _, id := range []string{"1", "2", "3", "2"} {
		l = remember(l, id)
	}
	if got := ids(l); got != "2 3 1 " {
		t.Error(got)
	}
	before := slices.Clone(l)
	l2 := rename(l, "1", "  home ")
	if ids(l) != ids(before) {
		t.Error("changed in place")
	}
	if got := ids(remember(l2, "4")); got != "4 2 1home " {
		t.Error("oldest unnamed should go:", got)
	}
	l2 = rename(rename(l2, "2", "a"), "3", "b")
	if got := ids(remember(l2, "4")); got != "2a 3b 1home " {
		t.Error("all named: nothing should change:", got)
	}
	if got := ids(forget(l2, "3")); got != "2a 1home " {
		t.Error(got)
	}
}
