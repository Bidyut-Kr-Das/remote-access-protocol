package link

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/cc"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/interceptor/pkg/twcc"
	"github.com/pion/logging"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"

	"rap/internal/protocol"
)

var (
	ErrLost   = errors.New("link: connection lost")
	ErrEnded  = errors.New("link: ended by the other side")
	ErrClosed = errors.New("link: closed")
)

const (
	MinKbps, startKbps, MaxKbps = 150, 1500, 20000

	handshakeTime = 15 * time.Second
	pingEvery     = 250 * time.Millisecond
	lostAfter     = 4 * time.Second // of silence
)

// Channels. Both ends create the same ones up front, so a peer cannot open others, and there is no
// opening message to lose.
const (
	chanControl = "control" // keys, clicks, screen info: reliable, in order
	chanFast    = "fast"    // mouse movement, pings: late is worthless, so never resent
	chanClip    = "clip"    // clipboard: reliable, kept apart so a big paste cannot delay keys
)

var channels = []struct {
	name string
	max  int // longest message
}{
	{chanControl, 5 + 4*protocol.MaxCursor*protocol.MaxCursor},
	{chanFast, 16},
	{chanClip, protocol.MaxMessage},
}

// Conn is one live session, seen from either end.
type Conn struct {
	host  bool
	pc    *webrtc.PeerConnection
	sock  net.PacketConn
	chans map[string]*webrtc.DataChannel
	open  chan struct{} // all channels are up
	heard atomic.Int64  // when the peer last sent anything

	track *webrtc.TrackLocalStaticSample // host
	rate  *rate
	kf    atomic.Bool

	rtt atomic.Int64 // smoothed

	moveMu sync.Mutex
	move   protocol.MouseMove // last one sent, or received
	aim    protocol.MouseMove // received with the next click

	onMsg   func(protocol.Msg)
	onFrame func([]byte)

	ending atomic.Bool // End was called: nothing more is let in
	done   chan struct{}
	once   sync.Once
	err    error
}

// Handlers are called from the connection's goroutines; they must not block for long.
type Handlers struct {
	Msg   func(protocol.Msg)
	Frame func(au []byte) // viewer: one Annex B access unit, in order, starting at a keyframe

	Proven func() // viewer, optional: the password was right, the connection is being set up
}

func newConn(sock net.PacketConn, peer net.IP, host bool, h Handlers) (*Conn, error) {
	c := &Conn{host: host, sock: sock, chans: map[string]*webrtc.DataChannel{}, open: make(chan struct{}), done: make(chan struct{}),
		rate: newRate(), onMsg: h.Msg, onFrame: h.Frame}
	m, r := &webrtc.MediaEngine{}, &interceptor.Registry{}
	if err := m.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: webrtc.RTPCodecCapability{
		MimeType: webrtc.MimeTypeH264, ClockRate: 90000, SDPFmtpLine: "packetization-mode=1",
		RTCPFeedback: []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: webrtc.TypeRTCPFBTransportCC}},
	}, PayloadType: 96}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	if host {
		f, err := cc.NewInterceptor(func() (cc.BandwidthEstimator, error) { return c.rate, nil })
		if err != nil {
			return nil, err
		}
		r.Add(f)
		// Before the resender, so that a resent packet gets a number of its own for the estimate.
		if err := webrtc.ConfigureTWCCHeaderExtensionSender(m, r); err != nil {
			return nil, err
		}
		resend, err := nack.NewResponderInterceptor(nack.ResponderSize(4096))
		if err != nil {
			return nil, err
		}
		r.Add(resend)
	} else if err := webrtc.ConfigureTWCCSenderWithOptions(m, r, twcc.SendInterval(50*time.Millisecond)); err != nil {
		return nil, err
	}
	if err := webrtc.ConfigureRTCPReports(r); err != nil {
		return nil, err
	}
	logs := logging.NewDefaultLoggerFactory()
	logs.DefaultLogLevel = logging.LogLevelDisabled
	se := webrtc.SettingEngine{LoggerFactory: logs}
	se.SetICEUDPMux(webrtc.NewICEUDPMux(logs.NewLogger("ice"), sock))
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	se.SetRemoteIPFilter(func(ip net.IP) bool { return ip.Equal(peer) })  // talk to the proven peer only
	se.SetICETimeouts(2*time.Second, handshakeTime, 500*time.Millisecond) // watch gives up sooner
	// A resent packet arrives a round trip late; the default window of 64 would reject it as a replay.
	se.SetSRTPReplayProtectionWindow(8192)
	se.SetDTLSRetransmissionInterval(300 * time.Millisecond) // also a second by default, at every step of the setup
	se.SetSCTPRTOMin(150 * time.Millisecond)                 // the usual whole second is a long wait for a lost key
	se.SetSCTPRTOMax(time.Second)
	se.SetSCTPMaxMessageSize(protocol.MaxMessage)
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(m), webrtc.WithInterceptorRegistry(r), webrtc.WithSettingEngine(se)).
		NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		return nil, err
	}
	c.pc = pc
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		switch s {
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			go c.fail(ErrLost)
		}
	})
	pc.OnDataChannel(func(*webrtc.DataChannel) { go c.fail(errProtocol) })
	var left atomic.Int32
	left.Store(int32(len(channels)))
	for i, ch := range channels {
		id, negotiated := uint16(i), true
		init := &webrtc.DataChannelInit{ID: &id, Negotiated: &negotiated}
		if ch.name == chanFast {
			ordered, resends := false, uint16(0)
			init.Ordered, init.MaxRetransmits = &ordered, &resends
		}
		d, err := pc.CreateDataChannel(ch.name, init)
		if err != nil {
			pc.Close()
			return nil, err
		}
		c.chans[ch.name] = d
		c.use(d, ch.max)
		d.OnOpen(func() {
			if left.Add(-1) == 0 {
				close(c.open)
			}
		})
	}
	return c, nil
}

func (c *Conn) use(d *webrtc.DataChannel, max int) {
	d.OnMessage(func(m webrtc.DataChannelMessage) {
		c.heard.Store(time.Now().UnixNano())
		if len(m.Data) > max {
			go c.fail(protocol.ErrBad)
			return
		}
		msg, err := protocol.Unmarshal(m.Data)
		if err != nil {
			go c.fail(err)
			return
		}
		switch msg := msg.(type) {
		case protocol.Ping:
			c.Send(protocol.Pong{T: msg.T})
		case protocol.Pong:
			c.pong(msg)
		case protocol.Bye:
			go c.fail(ErrEnded)
		default:
			if (protocol.FromViewer(msg) == c.host || isClip(msg)) && !c.ending.Load() {
				c.deliver(msg, d.Label())
			}
		}
	})
	d.OnClose(func() { go c.fail(ErrLost) })
}

func isClip(m protocol.Msg) bool { _, ok := m.(protocol.Clipboard); return ok }

// deliver passes m on. Mouse positions arrive on two channels: on the fast one in any order, so one
// that was overtaken is dropped, and on the control one just before each click, to land it where it
// was aimed even if the pointer has moved on since.
func (c *Conn) deliver(m protocol.Msg, name string) {
	c.moveMu.Lock()
	defer c.moveMu.Unlock()
	switch t := m.(type) {
	case protocol.MouseMove:
		if name == chanControl {
			c.aim = t
			return
		}
		if !after(t.N, c.move.N) {
			return
		}
		c.move = t
	case protocol.Button, protocol.Wheel:
		if c.aim.N != 0 {
			c.onMsg(c.aim)
		}
		c.onMsg(m)
		if after(c.move.N, c.aim.N) {
			c.onMsg(c.move)
		} else {
			c.move = c.aim
		}
		return
	}
	c.onMsg(m)
}

func (c *Conn) pong(m protocol.Pong) {
	d := time.Now().UnixNano() - int64(m.T)
	if d <= 0 || d > int64(10*time.Second) {
		return
	}
	if old := c.rtt.Load(); old != 0 {
		d = (7*old + d) / 8
	}
	c.rtt.Store(d)
}

// Send queues m on the channel it belongs to. Mouse movement may get lost, nothing else does.
func (c *Conn) Send(m protocol.Msg) error {
	name := chanControl
	switch t := m.(type) {
	case protocol.MouseMove:
		c.moveMu.Lock()
		t.N = c.move.N + 1
		c.move = t
		c.moveMu.Unlock()
		m, name = t, chanFast
	case protocol.Button, protocol.Wheel:
		// The position may be lost or late on the fast channel; a click must not land elsewhere.
		c.moveMu.Lock()
		at := c.move
		at.N++
		moved := c.move.N != 0
		c.move = at
		c.moveMu.Unlock()
		if moved {
			c.write(chanControl, at)
		}
	case protocol.CursorPos, protocol.Ping, protocol.Pong:
		name = chanFast
	case protocol.Clipboard:
		name = chanClip
	}
	return c.write(name, m)
}

func (c *Conn) write(name string, m protocol.Msg) error {
	select {
	case <-c.done:
		return c.err
	case <-c.open:
	}
	d := c.chans[name]
	if name == chanFast && d.BufferedAmount() > 4096 {
		return nil // link is stuck: old positions only add delay
	}
	if d.BufferedAmount() > 1<<20 {
		go c.fail(ErrLost)
		return ErrLost
	}
	return d.Send(protocol.Marshal(m))
}

// RTT is the smoothed round trip, 0 until measured.
func (c *Conn) RTT() time.Duration { return time.Duration(c.rtt.Load()) }

func (c *Conn) Done() <-chan struct{} { return c.done }

// Err is why the connection ended; valid once Done is closed.
func (c *Conn) Err() error { return c.err }

func (c *Conn) Close() { c.fail(ErrClosed) }

// End closes the session and tells the other side it was on purpose, so it does not reconnect.
func (c *Conn) End() {
	c.ending.Store(true)
	if c.Send(protocol.Bye{}) == nil {
		select { // the other side hangs up on hearing it
		case <-c.done:
		case <-time.After(300*time.Millisecond + min(c.RTT(), time.Second)): // the other side can fake the RTT
		}
	}
	c.Close()
}

func (c *Conn) fail(err error) {
	c.once.Do(func() {
		c.err = err
		close(c.done)
		c.pc.Close()
		c.sock.Close()
	})
}

// Silence is how long ago the peer last sent anything.
func (c *Conn) Silence() time.Duration { return time.Since(time.Unix(0, c.heard.Load())) }

// watch pings from both ends, so both know the round trip and notice a dead link.
func (c *Conn) watch() {
	t := time.NewTicker(pingEvery)
	defer t.Stop()
	for {
		c.Send(protocol.Ping{T: uint64(time.Now().UnixNano())})
		select {
		case <-c.done:
			return
		case <-t.C:
		}
		if c.Silence() > lostAfter {
			c.fail(ErrLost)
			return
		}
	}
}

func (c *Conn) wait(ctx context.Context) error {
	select {
	case <-c.open:
		c.heard.Store(time.Now().UnixNano())
		go c.watch()
		return nil
	case <-c.done:
		return c.err
	case <-ctx.Done():
		c.Close()
		return ctx.Err()
	}
}

func marshalSDP(d *webrtc.SessionDescription) ([]byte, error) { return json.Marshal(d) }

func (c *Conn) local(ctx context.Context, d webrtc.SessionDescription) ([]byte, error) {
	g := webrtc.GatheringCompletePromise(c.pc)
	if err := c.pc.SetLocalDescription(d); err != nil {
		return nil, err
	}
	select {
	case <-g:
		return marshalSDP(c.pc.LocalDescription())
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *Conn) remote(b []byte, typ webrtc.SDPType) error {
	var d webrtc.SessionDescription
	if err := json.Unmarshal(b, &d); err != nil {
		return err
	}
	if d.Type != typ {
		return errProtocol
	}
	return c.pc.SetRemoteDescription(d)
}

func peerIP(c net.Conn) (net.IP, error) {
	h, _, err := net.SplitHostPort(c.RemoteAddr().String())
	if err != nil {
		return nil, err
	}
	ip := net.ParseIP(h)
	if ip == nil {
		return nil, fmt.Errorf("link: bad peer address %q", h)
	}
	return ip, nil
}

func deadline(ctx context.Context, sig net.Conn) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTime)
	d, _ := ctx.Deadline()
	sig.SetDeadline(d)
	stop := context.AfterFunc(ctx, func() { sig.SetDeadline(time.Unix(1, 0)) }) // cancel unblocks reads
	return ctx, func() { stop(); cancel() }
}

// Dial opens a session as the viewer. sig is a fresh stream to the host and is closed; sock carries
// the session and is closed with it.
func Dial(ctx context.Context, sig net.Conn, sock net.PacketConn, hostID, password string, h Handlers) (*Conn, error) {
	defer sig.Close()
	ctx, cancel := deadline(ctx, sig)
	defer cancel()
	c, err := dial(ctx, sig, sock, hostID, password, h)
	if err != nil {
		sock.Close()
		return nil, err
	}
	return c, nil
}

func dial(ctx context.Context, sig net.Conn, sock net.PacketConn, hostID, password string, h Handlers) (*Conn, error) {
	ip, err := peerIP(sig)
	if err != nil {
		return nil, err
	}
	c, err := newConn(sock, ip, false, h)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Conn, error) { c.fail(err); return nil, err }
	c.pc.OnTrack(func(t *webrtc.TrackRemote, _ *webrtc.RTPReceiver) { c.receive(t) })
	if _, err := c.pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo,
		webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
		return fail(err)
	}
	o, err := c.pc.CreateOffer(nil)
	if err != nil {
		return fail(err)
	}
	offer, err := c.local(ctx, o)
	if err != nil {
		return fail(err)
	}
	answer, err := authViewer(sig, hostID, password, offer)
	if err != nil {
		return fail(err)
	}
	if h.Proven != nil {
		h.Proven()
	}
	if err := c.remote(answer, webrtc.SDPTypeAnswer); err != nil {
		return fail(err)
	}
	if err := c.wait(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// Accept answers one viewer. claim runs once the password is proven and may return ErrBusy.
func Accept(ctx context.Context, sig net.Conn, listen func() (net.PacketConn, error), hostID, password string,
	lim *Limiter, claim func() error, h Handlers) (*Conn, error) {
	defer sig.Close()
	ctx, cancel := deadline(ctx, sig)
	defer cancel()
	ip, err := peerIP(sig)
	if err != nil {
		return nil, err
	}
	var c *Conn
	err = authHost(sig, hostID, password, ip.String(), lim, func(offer []byte) ([]byte, error) {
		if err := claim(); err != nil {
			return nil, err
		}
		sock, err := listen()
		if err != nil {
			return nil, err
		}
		if c, err = newConn(sock, ip, true, h); err != nil {
			sock.Close()
			return nil, err
		}
		return c.answer(ctx, offer)
	})
	if err != nil {
		if c != nil {
			c.fail(err)
		}
		return nil, err
	}
	if err := c.wait(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Conn) answer(ctx context.Context, offer []byte) ([]byte, error) {
	var err error
	c.track, err = webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264}, "video", "rap")
	if err != nil {
		return nil, err
	}
	if err := c.remote(offer, webrtc.SDPTypeOffer); err != nil {
		return nil, err
	}
	snd, err := c.pc.AddTrack(c.track)
	if err != nil {
		return nil, err
	}
	go c.feedback(snd)
	a, err := c.pc.CreateAnswer(nil)
	if err != nil {
		return nil, err
	}
	return c.local(ctx, a)
}

// feedback drains RTCP, which also feeds the interceptors, and notes keyframe requests.
func (c *Conn) feedback(s *webrtc.RTPSender) {
	for {
		ps, _, err := s.ReadRTCP()
		if err != nil {
			return
		}
		c.heard.Store(time.Now().UnixNano())
		for _, p := range ps {
			switch p.(type) {
			case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
				c.kf.Store(true)
			}
		}
	}
}

// WantKeyFrame reports, once, that the viewer cannot continue without a keyframe.
func (c *Conn) WantKeyFrame() bool { return c.kf.Swap(false) }

// Kbps is what the link can carry right now, as estimated from the viewer's feedback.
func (c *Conn) Kbps() int { return c.rate.get() }

// SendFrame sends one Annex B access unit that stays on screen for about d. It blocks while the packets
// are spread out, briefly unless the frame is far bigger than the link likes.
func (c *Conn) SendFrame(au []byte, d time.Duration) error {
	select {
	case <-c.done:
		return c.err
	default:
		return c.track.WriteSample(media.Sample{Data: au, Duration: d})
	}
}

func (c *Conn) receive(t *webrtc.TrackRemote) {
	a := newAssembler()
	ssrc := uint32(t.SSRC())
	for {
		// The deadline makes gaps get asked for again while nothing arrives.
		t.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		p, _, err := t.ReadRTP()
		now := time.Now()
		var ne net.Error
		switch {
		case err == nil:
			c.heard.Store(now.UnixNano())
			a.push(p, now)
		case errors.As(err, &ne) && ne.Timeout():
		default:
			return
		}
		out := a.poll(now, c.RTT())
		var fb []rtcp.Packet
		if len(out.nack) > 0 {
			fb = append(fb, &rtcp.TransportLayerNack{MediaSSRC: ssrc, Nacks: rtcp.NackPairsFromSequenceNumbers(out.nack)})
		}
		if out.pli {
			fb = append(fb, &rtcp.PictureLossIndication{MediaSSRC: ssrc})
		}
		if fb != nil {
			c.pc.WriteRTCP(fb)
		}
		for _, f := range out.frames {
			c.onFrame(f)
		}
	}
}

// NeedKeyFrame asks the host for a keyframe, after the decoder failed on a frame.
func (c *Conn) NeedKeyFrame() {
	for _, r := range c.pc.GetReceivers() {
		if t := r.Track(); t != nil {
			c.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(t.SSRC())}})
		}
	}
}
