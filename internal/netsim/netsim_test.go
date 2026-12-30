package netsim

import (
	"context"
	"io"
	"testing"
	"time"
)

func TestLink(t *testing.T) {
	l := New(Conditions{Delay: 30 * time.Millisecond, Kbps: 8000})
	defer l.Close()
	ln, err := l.A.Listen(7)
	if err != nil {
		t.Fatal(err)
	}
	const n = 1 << 20
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		c.Write(make([]byte, n))
		c.Close()
	}()
	start := time.Now()
	c, err := l.B.Dial(context.Background(), l.A, 7)
	if err != nil {
		t.Fatal(err)
	}
	if rtt := time.Since(start); rtt < 60*time.Millisecond || rtt > 200*time.Millisecond {
		t.Errorf("connect took %v, want about 60ms", rtt)
	}
	start = time.Now()
	if got, err := io.Copy(io.Discard, c); err != nil || got != n {
		t.Fatalf("got %d bytes, %v", got, err)
	}
	// 1 MiB at 8 Mbit/s is 1.05 s before protocol overhead and slow start.
	if d := time.Since(start); d < time.Second || d > 6*time.Second {
		t.Errorf("1 MiB took %v, want 1-6s", d)
	}
}

func TestLossAndCut(t *testing.T) {
	l := New(Conditions{Loss: 0.2})
	defer l.Close()
	a, err := l.A.ListenPacket(9)
	if err != nil {
		t.Fatal(err)
	}
	b, err := l.B.ListenPacket(9)
	if err != nil {
		t.Fatal(err)
	}
	send := func(n int) (got int) {
		done := make(chan int)
		go func() {
			buf, k := make([]byte, 64), 0
			for {
				b.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
				if _, _, err := b.ReadFrom(buf); err != nil {
					done <- k
					return
				}
				k++
			}
		}()
		for i := range n {
			a.WriteTo([]byte("x"), b.LocalAddr())
			if i%50 == 0 {
				time.Sleep(time.Millisecond) // let the receive buffer drain
			}
		}
		return <-done
	}
	if got := send(2000); got < 1450 || got > 1750 {
		t.Errorf("%d of 2000 arrived at 20%% loss", got)
	}
	l.Cut(true)
	if got := send(50); got != 0 {
		t.Errorf("%d packets crossed a cut link", got)
	}
	l.Cut(false)
	if got := send(50); got == 0 {
		t.Error("nothing arrived after the link came back")
	}
}
