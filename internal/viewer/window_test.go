//go:build windowtest

// A dev-only run of the real window:
//
//	RAP_SHOTS=<dir> go test -tags windowtest -run Window -v ./internal/viewer
package viewer

import (
	"encoding/json"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/hajimehoshi/ebiten/v2"

	"rap/internal/protocol"
)

type report struct {
	Drawn   map[int]int64 // picture number to when it was drawn
	Decode  []time.Duration
	Upload  []time.Duration
	Draws   int
	CPUIdle time.Duration // over idleFor of a still picture
}

const idleFor = 3 * time.Second

func cpuTime() time.Duration {
	var c, e, k, u syscall.Filetime
	h, _ := syscall.GetCurrentProcess()
	syscall.GetProcessTimes(h, &c, &e, &k, &u)
	ticks := func(f syscall.Filetime) int64 { return int64(f.HighDateTime)<<32 | int64(f.LowDateTime) }
	return time.Duration(100 * (ticks(k) + ticks(u)))
}

func init() {
	realChild = func() {
		noHook = os.Getenv("RAP_KEYS") == ""
		if !noHook {
			inFront = func() bool { return true } // Windows may refuse to bring the test to the front
			testStart = func(c *child) { time.AfterFunc(2*time.Second, func() { c.focus(true) }) }
			Main(os.Stdin, os.Stdout)
			return
		}
		dir := os.Getenv("RAP_SHOTS")
		var mu sync.Mutex
		rep := report{Drawn: map[int]int64{}}
		var want string
		save := func() {
			b, _ := json.Marshal(rep)
			os.WriteFile(filepath.Join(dir, "report.json"), b, 0o600)
		}
		testDecoded = func(d time.Duration) {
			mu.Lock()
			rep.Decode = append(rep.Decode, d)
			mu.Unlock()
		}
		testDrawn = func(screen *ebiten.Image, shown int) {
			mu.Lock()
			defer mu.Unlock()
			rep.Draws++
			if _, ok := rep.Drawn[shown]; !ok && shown > 0 {
				rep.Drawn[shown] = time.Now().UnixNano()
			}
			if want == "" {
				return
			}
			if want == "2-picture" { // WritePixels is deferred: reading a pixel back makes it happen
				probe, pix, one := ebiten.NewImage(1920, 1080), make([]byte, 4*1920*1080), make([]byte, 4)
				for range 20 {
					start := time.Now()
					probe.WritePixels(pix)
					probe.SubImage(image.Rect(0, 0, 1, 1)).(*ebiten.Image).ReadPixels(one)
					rep.Upload = append(rep.Upload, time.Since(start))
				}
				probe.Deallocate()
			}
			out := image.NewRGBA(screen.Bounds())
			screen.ReadPixels(out.Pix)
			f, _ := os.Create(filepath.Join(dir, want+".png"))
			png.Encode(f, out)
			f.Close()
			want = ""
		}
		testStart = func(c *child) {
			go func() {
				for range time.Tick(20 * time.Millisecond) {
					b, err := os.ReadFile(filepath.Join(dir, "cmd"))
					if err != nil {
						continue
					}
					os.Remove(filepath.Join(dir, "cmd"))
					var cmd struct {
						Op      string
						M, X, Y int
						Name    string
					}
					json.Unmarshal(b, &cmd)
					switch cmd.Op {
					case "shot":
						mu.Lock()
						want = cmd.Name
						mu.Unlock()
						c.mu.Lock()
						c.dirty = true
						c.mu.Unlock()
						ebiten.ScheduleFrame()
					case "post": // to our own window only
						pPostMessage.Call(hwnd.Load(), uintptr(cmd.M), uintptr(cmd.X), uintptr(cmd.Y))
					case "size":
						pSetWindowPos.Call(hwnd.Load(), 0, 40, 40, uintptr(cmd.X), uintptr(cmd.Y), 0x14)
					case "full":
						c.toggleFullscreen()
					case "idle":
						before := cpuTime()
						time.Sleep(idleFor)
						mu.Lock()
						rep.CPUIdle = cpuTime() - before
						mu.Unlock()
					case "save":
						mu.Lock()
						save()
						mu.Unlock()
					}
				}
			}()
		}
		if err := Main(os.Stdin, os.Stdout); err != nil {
			os.Stderr.WriteString(err.Error())
			os.Exit(1)
		}
	}
}

func TestWindow(t *testing.T) {
	dir := os.Getenv("RAP_SHOTS")
	if dir == "" {
		t.Skip("set RAP_SHOTS")
	}
	const sw, sh, n = 1920, 1080, 90
	aus := encode(t, sw, sh, n)
	w, err := Open("123456789")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	var msgs []protocol.Msg
	var mu sync.Mutex
	go func() {
		for {
			select {
			case m := <-w.Msgs():
				mu.Lock()
				msgs = append(msgs, m)
				mu.Unlock()
			case <-w.Done():
				return
			}
		}
	}()
	command := func(c map[string]any) {
		b, _ := json.Marshal(c)
		os.WriteFile(filepath.Join(dir, "tmp"), b, 0o600)
		os.Rename(filepath.Join(dir, "tmp"), filepath.Join(dir, "cmd"))
		time.Sleep(200 * time.Millisecond)
	}
	shot := func(name string) {
		command(map[string]any{"Op": "shot", "Name": name})
		time.Sleep(300 * time.Millisecond)
	}
	post := func(m, x, y int) { command(map[string]any{"Op": "post", "M": m, "X": x, "Y": y}) }

	time.Sleep(time.Second)
	shot("1-starting")

	// A plain arrow, premultiplied.
	cur := protocol.Cursor{W: 24, H: 24, Pix: make([]byte, 4*24*24)}
	for y := range 18 {
		for x := range y*2/3 + 1 {
			v := byte(255)
			if x == 0 || x == y*2/3 || y == 17 {
				v = 0
			}
			copy(cur.Pix[4*(y*24+x):], []byte{v, v, v, 255})
		}
	}
	w.Send(protocol.Screen{W: sw, H: sh})
	w.Send(cur)
	w.Send(protocol.CursorPos{X: 1400, Y: 800, Visible: true})
	sent := make([]int64, n)
	for i, au := range aus {
		sent[i] = time.Now().UnixNano()
		w.Frame(au)
		time.Sleep(time.Second / 30)
	}
	time.Sleep(500 * time.Millisecond)
	shot("2-picture")

	// Input through the real window procedure. The focus is claimed, not taken from anyone.
	post(wmSetFocus, 0, 0)
	post(wmMouseMove, 0, 100|100<<16)
	post(wmLDown, 1, 100|100<<16)
	post(wmLUp, 0, 100|100<<16)
	post(wmKillFocus, 0, 0)

	command(map[string]any{"Op": "idle"})
	time.Sleep(idleFor)

	w.SetConnected(false)
	time.Sleep(500 * time.Millisecond)
	shot("3-reconnecting")
	w.SetConnected(true)

	post(0x0112, 0xF030, 0) // WM_SYSCOMMAND SC_MAXIMIZE
	time.Sleep(500 * time.Millisecond)
	shot("4-maximised")
	post(0x0112, 0xF120, 0) // restore
	// A tall window, for the letterbox.
	command(map[string]any{"Op": "size", "X": 900, "Y": 900})
	time.Sleep(500 * time.Millisecond)
	shot("5-letterbox")

	command(map[string]any{"Op": "full"})
	time.Sleep(time.Second)
	shot("6-fullscreen")
	post(wmKeyDown, vkF11, 0) // and back, by the path used while reconnecting
	time.Sleep(time.Second)
	shot("7-windowed")

	command(map[string]any{"Op": "save"})
	var rep report
	b, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(b, &rep)
	var lat []time.Duration
	for i := range n {
		if at := rep.Drawn[i+1]; at != 0 {
			lat = append(lat, time.Duration(at-sent[i]))
		}
	}
	stats := func(d []time.Duration) (time.Duration, time.Duration) {
		if len(d) == 0 {
			return 0, 0
		}
		slices.Sort(d)
		return d[len(d)/2], d[len(d)*95/100]
	}
	m, p := stats(rep.Decode)
	t.Logf("decode 1080p: median %v p95 %v (%d)", m, p, len(rep.Decode))
	um, up := stats(rep.Upload)
	t.Logf("upload 1080p: median %v p95 %v", um, up)
	m, p = stats(lat)
	t.Logf("Frame() to drawn: median %v p95 %v (%d of %d drawn)", m, p, len(lat), n)
	t.Logf("draws %d, child CPU over %v still: %v", rep.Draws, idleFor, rep.CPUIdle)
	mu.Lock()
	t.Logf("from the child: %v", msgs)
	mu.Unlock()

	start := time.Now()
	w.Close()
	t.Logf("closed in %v, %v", time.Since(start), w.cmd.ProcessState)
}
