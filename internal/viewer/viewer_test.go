package viewer

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"rap/internal/h264"
	"rap/internal/protocol"
)

// realChild is set by the windowtest build, which opens real windows.
var realChild func()

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "-viewer" {
		if mode := os.Getenv("RAP_FAKE_CHILD"); mode != "" {
			fakeChild(mode)
		} else if realChild != nil {
			realChild()
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func fakeChild(mode string) {
	r := bufio.NewReader(os.Stdin)
	switch mode {
	case "exit":
	case "stuck":
		time.Sleep(time.Minute)
	case "forge": // a host-only message coming from the child
		writeFrame(os.Stdout, kindMsg, protocol.Marshal(protocol.Screen{W: 1, H: 1}))
		time.Sleep(time.Minute)
	case "huge":
		os.Stdout.Write([]byte{kindMsg, 0xff, 0xff, 0xff, 0xff})
		time.Sleep(time.Minute)
	case "echo": // answers the ID and each clipboard, until EOF
		for {
			kind, p, err := readFrame(r, downLimit)
			if err != nil {
				return
			}
			switch kind {
			case kindID:
				writeFrame(os.Stdout, kindMsg, protocol.Marshal(protocol.Clipboard{Text: string(p)}))
				writeFrame(os.Stdout, kindKeyFrame, nil)
			case kindMsg:
				writeFrame(os.Stdout, kindMsg, p)
			}
		}
	}
}

func open(t *testing.T, mode string) *Window {
	t.Setenv("RAP_FAKE_CHILD", mode)
	w, err := Open("123456789")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	return w
}

func wait[T any](t *testing.T, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("timed out")
		panic(0)
	}
}

func TestParentAndChild(t *testing.T) {
	w := open(t, "echo")
	if m := wait(t, w.Msgs()); m != (protocol.Clipboard{Text: "123456789"}) {
		t.Fatalf("got %#v", m)
	}
	wait(t, w.NeedKeyFrame())
	w.Send(protocol.Clipboard{Text: "hi"})
	if m := wait(t, w.Msgs()); m != (protocol.Clipboard{Text: "hi"}) {
		t.Fatalf("got %#v", m)
	}
	start := time.Now()
	w.Close() // the child leaves at EOF, well before it would be killed
	if d := time.Since(start); d >= killAfter || !w.cmd.ProcessState.Success() {
		t.Fatalf("child did not leave by itself: %v %v", d, w.cmd.ProcessState)
	}
}

func TestChildDeathAndBadOutput(t *testing.T) {
	for _, mode := range []string{"exit", "forge", "huge"} {
		w := open(t, mode)
		wait(t, w.Done())
		w.Frame([]byte{0, 0, 1, 0x41}) // harmless after the end
		w.Send(protocol.Screen{W: 1, H: 1})
		if len(w.msgs) != 0 {
			t.Error(mode, "let a message through")
		}
	}
}

func TestStuckChild(t *testing.T) {
	w := open(t, "stuck")
	au := append([]byte{0, 0, 1, 0x65}, make([]byte, 1<<20)...)
	start := time.Now()
	for range 50 {
		w.Frame(au)
		w.Send(protocol.CursorPos{X: 1})
		w.SetConnected(false)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatal("Frame blocked", d)
	}
	start = time.Now()
	w.Close()
	if d := time.Since(start); d > killAfter+2*time.Second {
		t.Fatal("Close took", d)
	}
}

func TestFrameDropping(t *testing.T) {
	w := &Window{wake: make(chan struct{}, 1), kf: make(chan struct{}, 1)}
	key, p := []byte{0, 0, 1, 0x65}, []byte{0, 0, 1, 0x41}
	for range maxQueued {
		w.Frame(p)
	}
	if len(w.aus) != maxQueued || len(w.kf) != 0 {
		t.Fatal("queue", len(w.aus))
	}
	w.Frame(p)
	if !w.skip || len(w.kf) != 1 || len(w.aus) != maxQueued {
		t.Fatal("full queue must drop and ask")
	}
	w.aus = w.aus[1:]
	w.Frame(p) // room again, but it depends on the dropped one
	if len(w.aus) != maxQueued-1 {
		t.Fatal("kept a frame after a gap")
	}
	w.Frame(key)
	if w.skip || len(w.aus) != maxQueued {
		t.Fatal("a keyframe must end the dropping", len(w.aus))
	}
	w.aus = w.aus[2:]
	for len(w.aus) < maxQueued {
		w.Frame(p)
	}
	w.Frame(key)
	if len(w.aus) != 1 || w.skip {
		t.Fatal("a keyframe must replace a full queue", len(w.aus))
	}
}

func TestPipe(t *testing.T) {
	var b bytes.Buffer
	writeFrame(&b, kindAU, []byte("abc"))
	if k, p, err := readFrame(&b, downLimit); k != kindAU || string(p) != "abc" || err != nil {
		t.Fatal(k, p, err)
	}
	for _, bad := range []string{"F\xff\xff\xff\xff", "Z\x00\x00\x00\x00", "I\x00\x00\x00\x11", "K\x00\x00\x00\x00"} {
		if _, _, err := readFrame(strings.NewReader(bad), downLimit); err != errPipe {
			t.Errorf("%q: %v", bad, err)
		}
	}
	if _, _, err := readFrame(strings.NewReader("F\x00\x00\x00\x02a"), downLimit); err != io.ErrUnexpectedEOF {
		t.Error(err)
	}
	if err := Main(strings.NewReader(""), io.Discard); err != nil {
		t.Error("EOF before the ID:", err)
	}
}

func FuzzPipe(f *testing.F) {
	f.Add([]byte("M\x00\x00\x00\x01\x24"))
	f.Add([]byte("F\x00\x00\x00\x08\x00\x00\x01\x67\x42\x00\x1f\xff"))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, limit := range []func(byte) int{downLimit, upLimit} {
			k, p, err := readFrame(bytes.NewReader(b), limit)
			if err == nil && len(p) > limit(k) {
				t.Fatal("over the limit")
			}
		}
		codedSize(b)
		parseSPS(b)
	})
}

func testInput() (in *input, got *[]protocol.Msg, tick func(time.Duration)) {
	got = new([]protocol.Msg)
	now := time.Unix(100, 0)
	var timer func()
	in = newInput(func(m protocol.Msg) { *got = append(*got, m) })
	in.now = func() time.Time { return now }
	in.after = func(_ time.Duration, f func()) { timer = f }
	return in, got, func(d time.Duration) {
		now = now.Add(d)
		if f := timer; f != nil {
			timer = nil
			f()
		}
	}
}

func expect(t *testing.T, got *[]protocol.Msg, want ...protocol.Msg) {
	t.Helper()
	if len(*got) != len(want) || len(want) > 0 && !reflect.DeepEqual(*got, want) {
		t.Fatalf("got %#v\nwant %#v", *got, want)
	}
	*got = nil
}

type (
	mv  = protocol.MouseMove
	key = protocol.Key
	btn = protocol.Button
)

func TestInput(t *testing.T) {
	in, got, tick := testInput()
	in.Key(0x41, true)
	in.Move(1, 1)
	in.Button(1, true, 1, 1)
	expect(t, got) // nothing without focus

	in.SetActive(true)
	in.Move(1, 1)
	in.Move(2, 2)
	in.Move(3, 3)
	expect(t, got, mv{X: 1, Y: 1})
	tick(moveEvery)
	expect(t, got, mv{X: 3, Y: 3}) // the last position always arrives

	in.Move(4, 4)
	in.Button(1, true, 5, 5)
	expect(t, got, mv{X: 5, Y: 5}, btn{N: 1, Down: true})
	tick(moveEvery)
	expect(t, got) // the replaced position does not arrive after the click

	in.Key(0xA0, true)
	in.Key(0x41, true)
	in.Key(0x41, true)  // repeat
	in.Key(0x42, false) // never went down there
	in.Key(0xFF, true)  // Fn: not a key the host accepts
	expect(t, got, key{VK: 0xA0, Down: true}, key{VK: 0x41, Down: true}, key{VK: 0x41, Down: true})

	in.SetActive(false) // focus lost with Shift, A and a button held
	in.SetActive(false)
	expect(t, got, protocol.Release{})
	if in.Held() {
		t.Fatal("button still held")
	}
	in.SetActive(true)
	in.Key(0xA2, true)
	in.Lift() // Ctrl+Alt+Del: the release happens on the secure desktop
	in.Key(0xA2, false)
	expect(t, got, key{VK: 0xA2, Down: true}, protocol.Release{})
	in.Key(0xA0, false)
	in.Button(1, false, 5, 5)
	expect(t, got)
}

func TestKeyFilter(t *testing.T) {
	var f keyFilter
	check := func(vk, scan uint32, up, fg, down bool, want keyAction) {
		t.Helper()
		if got := f.filter(vk, scan, up, fg, down); got != want {
			t.Fatalf("vk %#x up=%v: got %v want %v", vk, up, got, want)
		}
	}
	// Alt+Tab into the window: Alt went down before we had focus, so this PC must get its release.
	check(vkLMenu, 0, false, true, true, keyPass)
	check(vkLMenu, 0, true, true, true, keyPass)
	// Eaten down, eaten repeat and release.
	check(0x41, 0, false, true, false, keyForward)
	check(0x41, 0, false, true, false, keyForward)
	check(0x41, 0, true, true, false, keyForward)
	// Focus left while held: still eaten, so no lone release appears here.
	check(0x5B, 0, false, true, false, keyForward)
	check(0x5B, 0, true, false, false, keySwallow)
	// Not focused: untouched.
	check(0x41, 0, false, false, false, keyPass)
	check(0x41, 0, true, false, true, keyPass)
	// AltGr.
	check(vkLControl, altGrScan, false, true, false, keySwallow)
	check(vkRMenu, 0x38, false, true, false, keyForward)
	check(vkLControl, altGrScan, true, true, false, keySwallow)
	check(vkRMenu, 0x38, true, true, false, keyForward)
	// F11 stays here, once per press.
	check(vkF11, 0, false, true, false, keyFullscreen)
	check(vkF11, 0, false, true, false, keySwallow)
	check(vkF11, 0, true, true, false, keySwallow)
	// Ctrl+Alt+Del stays here.
	check(vkLControl, 0x1d, false, true, false, keyForward)
	check(vkLMenu, 0x38, false, true, false, keyForward)
	check(vkDelete, 0x53, false, true, false, keySecure)
}

func TestVideoSize(t *testing.T) {
	for _, c := range [][6]int{
		{1920, 1080, 1920, 1088, 1920, 1080},
		{2560, 1440, 1920, 1088, 1920, 1088}, // scaled: h is already whole blocks
		{2560, 1600, 1280, 800, 1280, 800},
		{1366, 768, 1376, 768, 1366, 768},
		{0, 0, 640, 480, 640, 480},
	} {
		if w, h := videoSize(c[0], c[1], c[2], c[3]); w != c[4] || h != c[5] {
			t.Errorf("%v: got %dx%d", c, w, h)
		}
	}
}

func TestCodedSize(t *testing.T) {
	if !h264.Available() {
		t.Skip("no H.264 here")
	}
	for _, s := range [][4]int{{1920, 1080, 1920, 1088}, {1366, 768, 1376, 768}, {640, 360, 640, 368}} {
		au := encode(t, s[0], s[1], 1)[0]
		if w, h, ok := codedSize(au); !ok || w != s[2] || h != s[3] {
			t.Errorf("%v: got %dx%d %v", s, w, h, ok)
		}
	}
}
