// Package netsim joins two in-memory hosts with a bad link, for tests on one PC. Both ends run
// gVisor's TCP/IP stack, the one embedded Tailscale uses, so TCP reacts to loss as it does there.
package netsim

import (
	"context"
	"math/rand/v2"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"gvisor.dev/gvisor/pkg/buffer"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/adapters/gonet"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/link/channel"
	"gvisor.dev/gvisor/pkg/tcpip/network/ipv4"
	"gvisor.dev/gvisor/pkg/tcpip/stack"
	"gvisor.dev/gvisor/pkg/tcpip/transport/tcp"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"
)

const mtu = 1280 // Tailscale's

// Conditions apply to each direction separately.
type Conditions struct {
	Delay time.Duration // one way
	Loss  float64       // 0..1
	Kbps  int           // 0 = unlimited
	Queue time.Duration // longest wait in the bottleneck before packets drop; 0 = 200 ms
}

// Link is two hosts, A and B, joined by one wire.
type Link struct {
	A, B   *Host
	cond   atomic.Pointer[Conditions]
	cut    atomic.Bool
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// Host is one end of a Link.
type Host struct {
	Addr netip.Addr
	st   *stack.Stack
	ep   *channel.Endpoint
}

func New(c Conditions) *Link {
	ctx, cancel := context.WithCancel(context.Background())
	l := &Link{A: newHost("10.0.0.1"), B: newHost("10.0.0.2"), cancel: cancel}
	l.Set(c)
	l.wg.Add(2)
	go l.pump(ctx, l.A, l.B)
	go l.pump(ctx, l.B, l.A)
	return l
}

// Set changes the link while it runs.
func (l *Link) Set(c Conditions) {
	if c.Queue == 0 {
		c.Queue = 200 * time.Millisecond
	}
	l.cond.Store(&c)
}

// Cut drops every packet until it is called with false.
func (l *Link) Cut(on bool) { l.cut.Store(on) }

func (l *Link) Close() {
	l.cancel()
	l.wg.Wait()
	for _, h := range []*Host{l.A, l.B} {
		h.st.Close()
		h.ep.Close()
	}
}

func newHost(ip string) *Host {
	h := &Host{Addr: netip.MustParseAddr(ip), ep: channel.New(4096, mtu, "")}
	h.st = stack.New(stack.Options{
		NetworkProtocols:   []stack.NetworkProtocolFactory{ipv4.NewProtocol},
		TransportProtocols: []stack.TransportProtocolFactory{tcp.NewProtocol, udp.NewProtocol},
	})
	// What wgengine/netstack sets: SACK on, RACK off, CUBIC, up to 8 MiB / 6 MiB buffers.
	sack, rack, cc := tcpip.TCPSACKEnabled(true), tcpip.TCPRecovery(0), tcpip.CongestionControlOption("cubic")
	h.st.SetTransportProtocolOption(tcp.ProtocolNumber, &sack)
	h.st.SetTransportProtocolOption(tcp.ProtocolNumber, &rack)
	h.st.SetTransportProtocolOption(tcp.ProtocolNumber, &cc)
	rx := tcpip.TCPReceiveBufferSizeRangeOption{Min: tcp.MinBufferSize, Default: tcp.DefaultReceiveBufferSize, Max: 8 << 20}
	tx := tcpip.TCPSendBufferSizeRangeOption{Min: tcp.MinBufferSize, Default: tcp.DefaultSendBufferSize, Max: 6 << 20}
	h.st.SetTransportProtocolOption(tcp.ProtocolNumber, &rx)
	h.st.SetTransportProtocolOption(tcp.ProtocolNumber, &tx)
	must(h.st.CreateNIC(1, h.ep))
	must(h.st.AddProtocolAddress(1, tcpip.ProtocolAddress{
		Protocol:          ipv4.ProtocolNumber,
		AddressWithPrefix: tcpip.AddrFrom4(h.Addr.As4()).WithPrefix(),
	}, stack.AddressProperties{}))
	h.st.SetRouteTable([]tcpip.Route{{Destination: header.IPv4EmptySubnet, NIC: 1}})
	return h
}

func must(err tcpip.Error) {
	if err != nil {
		panic("netsim: " + err.String())
	}
}

type packet struct {
	at time.Time
	b  []byte
}

// pump carries packets one way: bottleneck queue, then loss, then delay. Order is kept.
func (l *Link) pump(ctx context.Context, from, to *Host) {
	defer l.wg.Done()
	wire := make(chan packet, 1<<14)
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case p := <-wire:
				time.Sleep(time.Until(p.at))
				if l.cut.Load() {
					continue
				}
				pkt := stack.NewPacketBuffer(stack.PacketBufferOptions{Payload: buffer.MakeWithData(p.b)})
				to.ep.InjectInbound(ipv4.ProtocolNumber, pkt)
				pkt.DecRef()
			}
		}
	}()
	var free time.Time // when the bottleneck has sent everything queued so far
	for {
		pkt := from.ep.ReadContext(ctx)
		if pkt == nil {
			return
		}
		v := pkt.ToView()
		b := append([]byte(nil), v.AsSlice()...)
		v.Release()
		pkt.DecRef()
		c, now := l.cond.Load(), time.Now()
		if free.Before(now) {
			free = now
		}
		if free.Sub(now) > c.Queue || l.cut.Load() {
			continue
		}
		if c.Kbps > 0 {
			free = free.Add(time.Duration(len(b)*8) * time.Millisecond / time.Duration(c.Kbps))
		}
		if rand.Float64() < c.Loss {
			continue
		}
		select {
		case wire <- packet{free.Add(c.Delay), b}:
		default:
		}
	}
}

func (h *Host) full(port uint16) tcpip.FullAddress {
	return tcpip.FullAddress{NIC: 1, Addr: tcpip.AddrFrom4(h.Addr.As4()), Port: port}
}

func (h *Host) Listen(port uint16) (net.Listener, error) {
	return gonet.ListenTCP(h.st, h.full(port), ipv4.ProtocolNumber)
}

func (h *Host) Dial(ctx context.Context, to *Host, port uint16) (net.Conn, error) {
	return gonet.DialContextTCP(ctx, h.st, to.full(port), ipv4.ProtocolNumber)
}

func (h *Host) ListenPacket(port uint16) (net.PacketConn, error) {
	a := h.full(port)
	return gonet.DialUDP(h.st, &a, nil, ipv4.ProtocolNumber)
}
