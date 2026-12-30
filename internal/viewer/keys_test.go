//go:build windowtest

package viewer

import (
	"os"
	"testing"
	"time"
	"unsafe"

	"rap/internal/protocol"
)

// TestKeyboardHook presses F14, which nothing reacts to, with the viewer as if it were in front. For a few seconds
// it takes the whole keyboard:
//
//	RAP_KEYS=1 go test -tags windowtest -run KeyboardHook -v ./internal/viewer
func TestKeyboardHook(t *testing.T) {
	if os.Getenv("RAP_KEYS") == "" {
		t.Skip("set RAP_KEYS=1 to run this")
	}
	t.Setenv("RAP_SHOTS", t.TempDir())
	w, err := Open("123456789")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.Send(protocol.Screen{W: 800, H: 600})
	const f14 = 0x7D
	type key struct {
		kind        uint32
		_           uint32
		vk, scan    uint16
		flags, time uint32
		_           uint32
		extra       uintptr
		_           [8]byte
	}
	press := func(up uint32) {
		k := key{kind: 1, vk: f14, flags: up * 2}
		user32.NewProc("SendInput").Call(1, uintptr(unsafe.Pointer(&k)), unsafe.Sizeof(k))
	}
	for range 20 {
		time.Sleep(300 * time.Millisecond)
		press(0)
		press(1)
		var got []protocol.Msg
		for end := time.After(200 * time.Millisecond); ; {
			select {
			case m := <-w.Msgs():
				if k, ok := m.(protocol.Key); ok {
					got = append(got, k)
					continue
				}
				continue
			case <-end:
			}
			break
		}
		if len(got) == 0 {
			continue // not started yet
		}
		if len(got) != 2 || got[0] != (protocol.Key{VK: f14, Down: true}) || got[1] != (protocol.Key{VK: f14}) {
			t.Fatalf("got %#v", got)
		}
		return
	}
	t.Fatal("no key came through")
}
