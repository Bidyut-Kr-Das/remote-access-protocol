// Package tailnet runs Tailscale inside the app. A PC's 9-digit ID is its device name there, so IDs
// need no server of our own, and nothing listens on the open network.
package tailnet

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"tailscale.com/client/local"
	"tailscale.com/envknob"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/tsnet"
)

const (
	Port   = 7733
	prefix = "rap-"
)

var (
	ErrOffline      = errors.New("tailnet: that PC is not online")
	ErrNotConnected = errors.New("tailnet: not connected to Tailscale")
	ErrStranger     = errors.New("tailnet: caller belongs to another account")
)

type State int

const (
	Starting State = iota
	SignedOut
	SigningIn
	Connected
	Offline
)

type Status struct {
	State   State
	Account string
}

type Node struct {
	ts      *tsnet.Server
	lc      *local.Client
	openURL func(string)
	logf    func(string, ...any)
	cancel  context.CancelFunc
	wg      sync.WaitGroup

	mu      sync.Mutex
	st      Status
	asked   bool   // the user pressed Sign in
	lastURL string // already opened
}

// Start brings the node up in the background. openURL shows the sign-in page, only after SignIn.
func Start(dir, id string, openURL func(string), logf func(string, ...any)) (*Node, error) {
	return start(&tsnet.Server{Dir: dir}, id, openURL, logf)
}

func start(ts *tsnet.Server, id string, openURL func(string), logf func(string, ...any)) (*Node, error) {
	envknob.SetNoLogsNoSupport() // by default the library uploads its logs to Tailscale
	ts.Hostname = prefix + id
	ts.UserLogf = func(string, ...any) {} // it prints sign-in links, which are secrets
	n := &Node{ts: ts, openURL: openURL, logf: logf}
	if err := ts.Start(); err != nil {
		return nil, err
	}
	lc, err := ts.LocalClient()
	if err != nil {
		ts.Close()
		return nil, err
	}
	n.lc = lc
	ctx, cancel := context.WithCancel(context.Background())
	n.cancel = cancel
	n.wg.Add(1)
	go func() {
		defer n.wg.Done()
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			n.refresh(ctx)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	return n, nil
}

func (n *Node) refresh(ctx context.Context) {
	s, err := n.lc.StatusWithoutPeers(ctx)
	if err != nil {
		return
	}
	n.mu.Lock()
	old := n.st.State
	switch s.BackendState {
	case ipn.Running.String():
		n.asked, n.lastURL = false, ""
		n.st.State = Offline
		if s.Self != nil && s.Self.Online {
			n.st.State = Connected
		}
		if s.Self != nil {
			n.st.Account = s.User[s.Self.UserID].LoginName
		}
	case ipn.NeedsLogin.String():
		n.st = Status{State: SignedOut}
		if n.asked {
			n.st.State = SigningIn
		}
	case ipn.NeedsMachineAuth.String(): // an admin must approve this PC in the browser
		n.st.State = SigningIn
	default:
		if n.st.State != Offline {
			n.st.State = Starting
		}
		if n.asked {
			n.st.State = SigningIn
		}
	}
	show := ""
	if n.asked && s.AuthURL != "" && s.AuthURL != n.lastURL {
		n.lastURL, show = s.AuthURL, s.AuthURL
	}
	st := n.st.State
	n.mu.Unlock()
	if st != old {
		n.logf("tailscale: %s", [...]string{"starting", "signed out", "signing in", "connected", "offline"}[st])
	}
	if show != "" {
		// The link comes from the network and goes to the shell: accept a web address only.
		if u, err := url.Parse(show); err == nil && u.Scheme == "https" && u.Host != "" {
			n.openURL(u.String())
		}
	}
}

func (n *Node) Status() Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.st
}

// SignIn opens the browser on Tailscale's sign-in page.
func (n *Node) SignIn(ctx context.Context) error {
	n.mu.Lock()
	n.asked, n.lastURL = true, "" // pressing it again reopens a closed page
	n.mu.Unlock()
	// Signing out dropped the settings together with the account.
	prefs := ipn.NewPrefs()
	prefs.Hostname, prefs.ControlURL, prefs.WantRunning = n.ts.Hostname, n.ts.ControlURL, true
	if err := n.lc.Start(ctx, ipn.Options{UpdatePrefs: prefs}); err != nil {
		return err
	}
	return n.lc.StartLoginInteractive(ctx)
}

func (n *Node) SignOut(ctx context.Context) error {
	n.mu.Lock()
	n.asked = false
	n.mu.Unlock()
	err := n.lc.Logout(ctx)
	n.refresh(ctx)
	return err
}

func (n *Node) Close() error {
	n.cancel()
	err := n.ts.Close()
	n.wg.Wait()
	return err
}

// Listen accepts viewers. It sees the Tailscale network only, never the local network. IPv4 only, which
// every device has, so that each caller has one address to count its wrong passwords by.
func (n *Node) Listen() (net.Listener, error) {
	return n.ts.Listen("tcp4", ":"+strconv.Itoa(Port))
}

// Packets opens a UDP socket on this PC's Tailscale address, for one session.
func (n *Node) Packets() (net.PacketConn, error) {
	ip, _ := n.ts.TailscaleIPs()
	if !ip.IsValid() {
		return nil, ErrNotConnected
	}
	return n.ts.ListenPacket("udp", netip.AddrPortFrom(ip, 0).String())
}

func idOf(hostname string) string {
	id, ok := strings.CutPrefix(strings.ToLower(hostname), prefix)
	if !ok || !ValidID(id) {
		return ""
	}
	return id
}

func ValidID(id string) bool {
	return len(id) == 9 && strings.Trim(id, "0123456789") == ""
}

// Who identifies a caller by its Tailscale address, which cannot be faked. Only devices signed in to
// the same account as this PC pass; devices shared into the network do not.
func (n *Node) Who(ctx context.Context, addr net.Addr) (id, name string, err error) {
	w, err := n.lc.WhoIs(ctx, addr.String())
	if err != nil {
		return "", "", err
	}
	s, err := n.lc.StatusWithoutPeers(ctx)
	if err != nil {
		return "", "", err
	}
	if s.Self == nil || w.Node == nil || w.Node.IsTagged() || w.Node.User != s.Self.UserID {
		return "", "", ErrStranger
	}
	return idOf(w.Node.Hostinfo.Hostname()), w.Node.ComputedName, nil
}

func (n *Node) find(ctx context.Context, id string) (*ipnstate.PeerStatus, error) {
	if n.Status().State != Connected {
		return nil, ErrNotConnected
	}
	s, err := n.lc.Status(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range s.Peer { // an old sign-in of the same PC can linger, but offline
		if p.Online && p.UserID == s.Self.UserID && idOf(p.HostName) == id && len(p.TailscaleIPs) > 0 && !p.IsTagged() {
			return p, nil
		}
	}
	return nil, ErrOffline
}

// Dial connects to the PC with this ID.
func (n *Node) Dial(ctx context.Context, id string) (net.Conn, error) {
	p, err := n.find(ctx, id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ip := p.TailscaleIPs[0]
	for _, a := range p.TailscaleIPs {
		if a.Is4() { // what Listen listens on
			ip = a
		}
	}
	c, err := n.ts.Dial(ctx, "tcp", netip.AddrPortFrom(ip, Port).String())
	if err != nil {
		return nil, errors.Join(ErrOffline, err)
	}
	return c, nil
}

// Path says how traffic to an address travels right now: "direct" or "relayed through <region>".
func (n *Node) Path(ctx context.Context, addr net.Addr) string {
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return "unknown"
	}
	s, err := n.lc.Status(ctx)
	if err != nil {
		return "unknown"
	}
	for _, p := range s.Peer {
		for _, ip := range p.TailscaleIPs {
			if ip == ap.Addr() {
				if p.CurAddr != "" {
					return "direct"
				}
				return "relayed through " + p.Relay
			}
		}
	}
	return "unknown"
}
