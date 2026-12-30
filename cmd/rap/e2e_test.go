package main

import (
	"fmt"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"tailscale.com/net/netns"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"

	"rap/internal/app"
	"rap/internal/host"
	"rap/internal/input"
	"rap/internal/tailnet"
	"rap/internal/ui"
	"rap/internal/viewer"
)

var getHandles = windows.NewLazySystemDLL("kernel32.dll").NewProc("GetProcessHandleCount")

// The viewer window is this same program started again, as in rap.exe.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "-viewer" {
		if err := viewer.Main(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	os.Exit(m.Run())
}

// TestEndToEnd runs two whole copies of the app on this PC over a private Tailscale network: real
// screen, encoder, link and viewer window. It opens windows, so it runs only when asked:
// RAP_E2E=30s go test -run EndToEnd -v ./cmd/rap
func TestEndToEnd(t *testing.T) {
	dur, err := time.ParseDuration(os.Getenv("RAP_E2E"))
	if err != nil {
		t.Skip("set RAP_E2E to a duration to run this")
	}
	input.Send = func([]input.Event) {} // never touch the PC the test runs on
	netns.SetEnabled(false)
	c := &testcontrol.Server{DERPMap: integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"),
		AllNodesSameUser: true, AllOnline: true, Logf: logger.Discard}
	c.HTTPTestServer = httptest.NewUnstartedServer(c)
	c.HTTPTestServer.Start()
	defer c.HTTPTestServer.Close()
	t.Setenv("TS_CONTROL_URL", c.HTTPTestServer.URL)

	var mu sync.Mutex
	var streams []string
	logf := func(f string, a ...any) {
		s := fmt.Sprintf(f, a...)
		mu.Lock()
		defer mu.Unlock()
		if strings.HasPrefix(s, "host: ") {
			if streams = append(streams, s); len(streams)%30 != 1 {
				return
			}
		}
		t.Log(time.Now().Format("15:04:05 ") + s)
	}
	copyOf := func() (*app.App, *tailnet.Node) {
		dir := t.TempDir()
		set, err := app.Load(dir)
		if err != nil {
			t.Fatal(err)
		}
		n, err := tailnet.Start(dir+"/tailscale", set.ID(), func(string) {}, logf)
		if err != nil {
			t.Fatal(err)
		}
		return app.New(set, app.Parts{Net: n, NewSharer: func() app.Sharer { return sharer{host.New(logf)} },
			Open: func(id string) (app.Window, error) {
				w, err := viewer.Open(id)
				if err != nil {
					return nil, err
				}
				return w, nil
			},
			Show: func() {}, Hide: func() {}, Notify: func(string) {}, Logf: logf}), n
	}
	a, an := copyOf()
	defer an.Close()
	defer a.Close()
	b, bn := copyOf()
	defer bn.Close()
	defer b.Close()
	wait := func(what string, f func() bool) {
		t.Helper()
		for end := time.Now().Add(30 * time.Second); !f(); time.Sleep(50 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatalf("%s: %+v", what, b.State())
			}
		}
	}
	wait("not online", func() bool { return a.State().TS == ui.TSConnected && b.State().TS == ui.TSConnected })
	wait("no session", func() bool {
		if b.State().Phase != ui.Finding && b.State().Phase != ui.Checking && b.State().Phase != ui.Starting {
			b.Connect(a.State().ID, a.State().Password)
		}
		return a.State().Peer != nil
	})
	usage := func() string {
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		var h uint32
		getHandles.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&h)))
		return fmt.Sprintf("heap %.1f MB, from Windows %.0f MB, %d goroutines, %d handles", float64(m.HeapAlloc)/1e6, float64(m.Sys)/1e6, runtime.NumGoroutine(), h)
	}
	end := time.Now().Add(dur)
	for next := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(time.Second) {
		if a.State().Peer == nil {
			t.Fatal("the session ended by itself")
		}
		if time.Now().After(next) {
			next = time.Now().Add(max(dur/20, 10*time.Second))
			logf("usage: %s, delay %v", usage(), a.State().Peer.Delay.Round(100*time.Microsecond))
		}
	}
	mu.Lock()
	n := len(streams)
	if n > 0 {
		t.Log("last: " + streams[n-1])
	}
	mu.Unlock()
	if n == 0 {
		t.Error("nothing was streamed")
	}
	a.Kick()
	wait("viewer did not end", func() bool { return b.State().Phase == ui.Idle && a.State().Peer == nil })
}
