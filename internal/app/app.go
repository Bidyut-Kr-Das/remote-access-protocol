// Package app is RAP without its windows: it shares this PC, views others, and keeps the settings.
package app

import (
	"context"
	"errors"
	"maps"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"rap/internal/link"
	"rap/internal/protocol"
	"rap/internal/tailnet"
	"rap/internal/ui"
)

// Network is *tailnet.Node.
type Network interface {
	Status() tailnet.Status
	SignIn(context.Context) error
	SignOut(context.Context) error
	Listen() (net.Listener, error)
	Packets() (net.PacketConn, error)
	Who(context.Context, net.Addr) (id, name string, err error)
	Dial(ctx context.Context, id string) (net.Conn, error)
	Path(context.Context, net.Addr) string
}

// Sharer streams this PC's screen to one viewer; *host.Host.
type Sharer interface {
	Handlers() link.Handlers
	Run(*link.Conn) error
}

// Window shows another PC; *viewer.Window.
type Window interface {
	Frame(au []byte)
	Send(protocol.Msg)
	SetConnected(bool)
	SetDelay(time.Duration)
	Msgs() <-chan protocol.Msg
	NeedKeyFrame() <-chan struct{}
	Done() <-chan struct{}
	Close()
}

// Parts are what App is put together from.
type Parts struct {
	Net       Network
	NewSharer func() Sharer
	Open      func(id string) (Window, error)
	Show      func() // the control panel
	Hide      func()
	Notify    func(text string) // tells whoever sits at this PC
	Logf      func(string, ...any)
}

type App struct {
	p   Parts
	ctx context.Context
	end context.CancelFunc
	wg  sync.WaitGroup
	lim *link.Limiter

	mu      sync.Mutex
	set     *settings
	guest   *guest
	quiet   map[string]time.Time // addresses whose refusal was logged just now
	left    guest                // the last one whose connection dropped, since then
	phase   ui.Phase
	fault   ui.Fault
	target  string
	viewing *viewing
}

// guest is someone viewing this PC, from the moment they proved the password.
type guest struct {
	addr, id, name string
	since          time.Time
	password       string
	conn           *link.Conn         // nil while connecting
	cancel         context.CancelFunc // stops connecting
	gone           chan struct{}
}

type viewing struct {
	cancel context.CancelFunc
	done   chan struct{}
}

// Settings holds what must be known before the network starts.
type Settings struct{ s *settings }

func Load(dir string) (Settings, error) {
	s, err := loadSettings(filepath.Join(dir, "settings.json"))
	return Settings{s}, err
}

func (s Settings) ID() string { return s.s.ID }

func New(s Settings, p Parts) *App {
	a := &App{p: p, set: s.s, lim: link.NewLimiter(), quiet: map[string]time.Time{}}
	a.ctx, a.end = context.WithCancel(context.Background())
	a.goDo(a.listen)
	return a
}

// Close ends every session and waits for them.
func (a *App) Close() {
	a.Kick()
	a.Cancel()
	a.end()
	a.wg.Wait()
}

func (a *App) goDo(f func()) {
	a.wg.Add(1)
	go func() { defer a.wg.Done(); f() }()
}

func (a *App) State() ui.State {
	t := a.p.Net.Status()
	a.mu.Lock()
	defer a.mu.Unlock()
	st := ui.State{ID: a.set.ID, Password: a.set.password, Sharing: !a.set.SharingOff,
		TS: ui.TSState(t.State), Account: t.Account,
		Phase: a.phase, Target: a.target, Fault: a.fault, Saved: a.set.Saved}
	if g := a.guest; g != nil && g.conn != nil {
		st.Peer = &ui.Peer{ID: g.id, Name: g.name, Since: g.since, Delay: g.conn.RTT()}
	}
	return st
}

// change edits the settings and saves them.
func (a *App) change(f func(*settings)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	f(a.set)
	if err := a.set.save(); err != nil {
		a.p.Logf("settings not saved: %v", err)
	}
}

// NewPassword also ends the session of whoever got in with the old one.
func (a *App) NewPassword() {
	a.mu.Lock()
	err := a.set.newPassword()
	a.mu.Unlock()
	if err != nil {
		a.p.Logf("new password not saved: %v", err)
	}
	a.Kick()
}

func (a *App) Rename(id, name string) {
	a.change(func(s *settings) { s.Saved = rename(s.Saved, id, name) })
}
func (a *App) Remove(id string) { a.change(func(s *settings) { s.Saved = forget(s.Saved, id) }) }

func (a *App) SignIn() {
	a.goDo(func() {
		if err := a.p.Net.SignIn(a.ctx); err != nil {
			a.p.Logf("sign-in: %v", err)
		}
	})
}

func (a *App) SignOut() {
	a.Kick()
	a.Cancel()
	a.goDo(func() {
		a.mu.Lock()
		v, g := a.viewing, a.guest
		a.mu.Unlock()
		if g != nil {
			<-g.gone
		}
		if v != nil {
			<-v.done
		}
		if err := a.p.Net.SignOut(a.ctx); err != nil {
			a.p.Logf("sign-out: %v", err)
		}
	})
}

// --- sharing this PC

func (a *App) SetSharing(on bool) {
	a.change(func(s *settings) { s.SharingOff = !on })
	if !on {
		a.Kick()
	}
}

// listen runs for the life of the app. Closing the port to stop sharing would block it for up to a
// minute afterwards, so callers are hung up on instead, before anything they send is read.
func (a *App) listen() {
	for a.ctx.Err() == nil {
		ln, err := a.p.Net.Listen()
		if err == nil {
			stop := context.AfterFunc(a.ctx, func() { ln.Close() })
			a.accept(ln)
			stop()
			ln.Close()
		}
		if a.ctx.Err() == nil {
			a.p.Logf("not listening, trying again: %v", err)
		}
		select {
		case <-a.ctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
}

func (a *App) sharing() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return !a.set.SharingOff
}

const (
	maxHandshakes = 12
	maxFromOne    = 3 // so one device cannot keep the others out
)

func (a *App) accept(ln net.Listener) {
	var mu sync.Mutex
	total, from := 0, map[string]int{}
	for {
		sig, err := ln.Accept()
		if err != nil {
			return
		}
		if !a.sharing() {
			sig.Close()
			continue
		}
		addr, _, _ := net.SplitHostPort(sig.RemoteAddr().String())
		mu.Lock()
		full := total >= maxHandshakes || from[addr] >= maxFromOne
		if !full {
			total++
			from[addr]++
		}
		mu.Unlock()
		if full {
			sig.Close()
			continue
		}
		a.goDo(func() {
			a.serve(sig, addr, func() {
				mu.Lock()
				defer mu.Unlock()
				total--
				if from[addr]--; from[addr] == 0 {
					delete(from, addr)
				}
			})
		})
	}
}

// refused logs why a caller did not get in, at most every 10 s for one address, or a caller could push
// older lines out of the log.
func (a *App) refused(addr, format string, args ...any) {
	a.mu.Lock()
	now := time.Now()
	maps.DeleteFunc(a.quiet, func(_ string, t time.Time) bool { return now.Sub(t) > 10*time.Second })
	_, quiet := a.quiet[addr]
	if !quiet {
		a.quiet[addr] = now
	}
	a.mu.Unlock()
	if !quiet {
		a.p.Logf(format, args...)
	}
}

func (a *App) serve(sig net.Conn, addr string, ready func()) {
	var once sync.Once
	defer once.Do(ready)
	ctx, cancel := context.WithTimeout(a.ctx, 5*time.Second)
	id, name, err := a.p.Net.Who(ctx, sig.RemoteAddr())
	cancel()
	if err != nil {
		a.refused(addr, "refused a caller: %v", err)
		sig.Close()
		return
	}
	ctx, cancel = context.WithCancel(a.ctx)
	defer cancel()
	g := &guest{addr: addr, id: id, name: name, cancel: cancel, gone: make(chan struct{})}
	a.mu.Lock()
	self := a.set.ID
	g.password = a.set.password
	a.mu.Unlock()
	claimed := false
	defer func() {
		if claimed {
			a.mu.Lock()
			if a.guest == g {
				a.guest = nil
			}
			if g.conn != nil && errors.Is(g.conn.Err(), link.ErrLost) {
				a.left = guest{addr: addr, since: time.Now()}
			}
			a.mu.Unlock()
			close(g.gone)
		}
	}()
	sharer := a.p.NewSharer()
	c, err := link.Accept(ctx, sig, a.p.Net.Packets, self, g.password, a.lim, func() error {
		err := a.claim(g)
		claimed = err == nil
		return err
	}, sharer.Handlers())
	letGo := func() { sharer.Handlers().Msg(protocol.Release{}) } // input can arrive before the session starts
	if err != nil {
		letGo()
		a.refused(addr, "%s (%s) did not get in: %v", name, id, err)
		return
	}
	once.Do(ready)
	a.mu.Lock()
	if a.guest != g || a.set.SharingOff || ctx.Err() != nil { // taken over, switched off or kicked meanwhile
		a.mu.Unlock()
		c.End()
		letGo()
		return
	}
	g.conn, g.since = c, time.Now()
	back := a.left.addr == addr && time.Since(a.left.since) < time.Minute // a dropped connection
	a.mu.Unlock()
	if !back {
		a.p.Notify(name + " can now see and control this PC.")
	}
	a.p.Logf("%s (%s) is viewing this PC, %s", name, id, a.p.Net.Path(a.ctx, sig.RemoteAddr()))
	err = sharer.Run(c)
	c.Close()
	a.p.Logf("%s (%s) left after %v: %v", name, id, time.Since(g.since).Round(time.Second), err)
}

// claim makes g the one viewer. A PC whose connection dropped takes over its own old session, which
// may not have noticed yet.
func (a *App) claim(g *guest) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.set.SharingOff || a.set.password != g.password {
		return link.ErrBusy
	}
	if old := a.guest; old != nil {
		if old.addr != g.addr {
			return link.ErrBusy
		}
		old.cancel()
		if old.conn != nil {
			go old.conn.Close()
			a.left = guest{addr: g.addr, since: time.Now()}
		}
	}
	a.guest = g
	return nil
}

// Kick ends the session of whoever views this PC or is about to.
func (a *App) Kick() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if g := a.guest; g != nil {
		g.cancel()
		if c := g.conn; c != nil {
			a.goDo(c.End)
		}
	}
}

// --- viewing another PC

func (a *App) step(p ui.Phase, f ui.Fault, target string) {
	a.mu.Lock()
	a.phase, a.fault, a.target = p, f, target
	a.mu.Unlock()
}

// tidy forgives a password typed in capitals, with spaces or without its dash.
func tidy(password string) string {
	p := strings.Map(func(r rune) rune {
		if r == '-' || unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, password)
	if len(p) == 8 {
		p = p[:4] + "-" + p[4:]
	}
	return p
}

// Connect views the PC with this ID until its window is closed.
func (a *App) Connect(id, password string) {
	password = tidy(password)
	if !tailnet.ValidID(id) || password == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.viewing != nil {
		return
	}
	ctx, cancel := context.WithCancel(a.ctx)
	v := &viewing{cancel, make(chan struct{})}
	a.viewing, a.phase, a.fault, a.target = v, ui.Finding, ui.NoFault, id
	a.goDo(func() {
		fault := a.view(ctx, id, password)
		cancelled := ctx.Err() != nil
		cancel()
		a.mu.Lock()
		a.viewing, a.phase, a.fault = nil, ui.Idle, ui.NoFault
		if fault != ui.NoFault && !cancelled {
			a.phase, a.fault = ui.Failed, fault
		}
		a.mu.Unlock()
		close(v.done)
		if a.ctx.Err() == nil {
			a.p.Show()
		}
	})
}

// Cancel stops connecting or viewing.
func (a *App) Cancel() {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.viewing != nil {
		a.viewing.cancel()
	}
}

func faultOf(err error) ui.Fault {
	switch {
	case errors.Is(err, link.ErrWrongPassword):
		return ui.WrongPassword
	case errors.Is(err, link.ErrBusy):
		return ui.PCBusy
	case errors.Is(err, link.ErrLocked):
		return ui.TooManyTries
	case errors.Is(err, tailnet.ErrOffline), errors.Is(err, link.ErrRefused):
		return ui.PCOffline
	}
	return ui.ConnectFailed
}

func (a *App) view(ctx context.Context, id, password string) ui.Fault {
	var win Window
	defer func() {
		if win != nil {
			win.Close()
		}
	}()
	proven := func() error {
		a.step(ui.Starting, ui.NoFault, id)
		w, err := a.p.Open(id)
		if err == nil {
			win = w
		}
		return err
	}
	c, err := a.dial(ctx, id, password, func() Window { return win }, proven)
	if err != nil {
		if ctx.Err() == nil {
			a.p.Logf("connecting to %s: %v", id, err)
		}
		return faultOf(err)
	}
	a.change(func(s *settings) { s.Saved = remember(s.Saved, id) })
	a.p.Hide()
	for {
		err := a.pump(ctx, c, win)
		if !errors.Is(err, link.ErrLost) {
			a.p.Logf("stopped viewing %s: %v", id, err)
			return ui.NoFault
		}
		a.p.Logf("connection to %s lost, trying again", id)
		win.SetConnected(false)
		start := time.Now()
		if c, err = a.redial(ctx, id, password, win); err != nil {
			return faultOf(err)
		} else if c == nil {
			return ui.NoFault
		}
		a.p.Logf("reconnected to %s after %v", id, time.Since(start).Round(100*time.Millisecond))
		win.SetConnected(true)
	}
}

// redial tries until it works, or returns nil when the window is closed or ctx ends. It fails only on
// answers that trying again will not change.
func (a *App) redial(ctx context.Context, id, password string, win Window) (*link.Conn, error) {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	type result struct {
		c   *link.Conn
		err error
	}
	res := make(chan result, 1)
	go func() {
		for wait := time.Duration(0); ; wait = min(wait+500*time.Millisecond, 3*time.Second) {
			select {
			case <-ctx.Done():
				res <- result{}
				return
			case <-time.After(wait):
			}
			c, err := a.dial(ctx, id, password, func() Window { return win }, nil)
			if err == nil || errors.Is(err, link.ErrWrongPassword) || errors.Is(err, link.ErrBusy) || errors.Is(err, link.ErrVersion) {
				res <- result{c, err}
				return
			}
		}
	}()
	closed := win.Done()
	for {
		select {
		case <-win.Msgs(): // typed while disconnected: must not arrive later
		case <-closed:
			closed = nil
			stop()
		case r := <-res:
			if r.c != nil && ctx.Err() != nil {
				r.c.End()
				return nil, nil
			}
			return r.c, r.err
		}
	}
}

// dial makes one attempt. proven, if set, runs once the password is accepted.
func (a *App) dial(ctx context.Context, id, password string, win func() Window, proven func() error) (*link.Conn, error) {
	sig, err := a.p.Net.Dial(ctx, id)
	if err != nil {
		return nil, err
	}
	sock, err := a.p.Net.Packets()
	if err != nil {
		sig.Close()
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var openErr error
	h := link.Handlers{
		Msg:   func(m protocol.Msg) { win().Send(m) },
		Frame: func(au []byte) { win().Frame(au) },
	}
	if proven != nil {
		a.step(ui.Checking, ui.NoFault, id)
		h.Proven = func() {
			if openErr = proven(); openErr != nil {
				cancel()
			}
		}
	}
	peer := sig.RemoteAddr()
	c, err := link.Dial(ctx, sig, sock, id, password, h)
	if openErr != nil {
		if c != nil {
			c.End()
		}
		return nil, openErr
	}
	if err == nil {
		a.p.Logf("connected to %s, %s", id, a.p.Net.Path(ctx, peer))
	}
	return c, err
}

// pump moves input one way and side information the other until the connection or window ends.
func (a *App) pump(ctx context.Context, c *link.Conn, win Window) error {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case m := <-win.Msgs():
			if m != nil {
				c.Send(m)
			}
		case <-win.NeedKeyFrame():
			c.NeedKeyFrame()
		case <-t.C:
			win.SetDelay(c.RTT())
		case <-c.Done():
			return c.Err()
		case <-win.Done():
			c.End()
			return link.ErrClosed
		case <-ctx.Done():
			c.End()
			return ctx.Err()
		}
	}
}
