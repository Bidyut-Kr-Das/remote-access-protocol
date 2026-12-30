// Package viewer shows another PC's screen. The window is a child process of the same exe, so that a
// crash there, where the other PC's data is decoded, cannot stop sharing.
package viewer

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"rap/internal/h264"
	"rap/internal/protocol"
)

const (
	maxQueued = 8 // frames waiting for the child, about 130 ms of video
	killAfter = 2 * time.Second
)

// Window is the parent's handle on one viewing window.
type Window struct {
	cmd *exec.Cmd
	in  io.WriteCloser

	mu   sync.Mutex
	aus  [][]byte
	skip bool // dropping until the next keyframe
	// Only the newest of each matters, so a stuck child cannot make these pile up.
	screen, cursor, pos, clip, up, delay []byte
	asked                                time.Time

	wake      chan struct{}
	msgs      chan protocol.Msg
	kf        chan struct{}
	done      chan struct{}
	closing   chan struct{}
	closeOnce sync.Once
}

// Open starts the window for the PC with this ID. The ID goes over the pipe, never on the command line.
func Open(id string) (*Window, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, "-viewer")
	hideConsole(cmd)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	w := &Window{cmd: cmd, in: in, wake: make(chan struct{}, 1), msgs: make(chan protocol.Msg, 256),
		kf: make(chan struct{}, 1), done: make(chan struct{}), closing: make(chan struct{})}
	go w.write(id[:min(len(id), maxID)])
	go w.read(out)
	return w, nil
}

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// Frame queues one access unit and never blocks.
func (w *Window) Frame(au []byte) {
	if len(au) == 0 || len(au) > maxAU {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	key := h264.IsKeyFrame(au)
	if len(w.aus) >= maxQueued && key {
		w.aus = w.aus[:0] // a keyframe replaces everything before it
	}
	if len(w.aus) >= maxQueued || w.skip && !key {
		w.skip = true
		if time.Since(w.asked) >= 500*time.Millisecond { // again, in case the request is lost
			w.asked = time.Now()
			signal(w.kf)
		}
		return
	}
	w.skip = false
	w.aus = append(w.aus, bytes.Clone(au))
	signal(w.wake)
}

// Send passes on a message from the host.
func (w *Window) Send(m protocol.Msg) {
	var slot *[]byte
	switch m := m.(type) {
	case protocol.Screen:
		slot = &w.screen
	case protocol.Cursor:
		slot = &w.cursor
	case protocol.CursorPos:
		slot = &w.pos
	case protocol.Clipboard:
		if len(m.Text) > protocol.MaxClipboard {
			return
		}
		slot = &w.clip
	default:
		return
	}
	w.set(slot, protocol.Marshal(m))
}

func (w *Window) set(slot *[]byte, b []byte) {
	w.mu.Lock()
	*slot = b
	w.mu.Unlock()
	signal(w.wake)
}

// SetConnected false keeps the last picture and shows "Reconnecting" over it.
func (w *Window) SetConnected(up bool) {
	b := []byte{0}
	if up {
		b[0] = 1
	}
	w.set(&w.up, b)
}

func (w *Window) SetDelay(rtt time.Duration) {
	w.set(&w.delay, binary.BigEndian.AppendUint64(nil, uint64(rtt)))
}

func (w *Window) Msgs() <-chan protocol.Msg     { return w.msgs }
func (w *Window) NeedKeyFrame() <-chan struct{} { return w.kf }
func (w *Window) Done() <-chan struct{}         { return w.done }

// Close ends the child, and kills it if it does not leave in time.
func (w *Window) Close() {
	w.closeOnce.Do(func() {
		close(w.closing)
		// Armed first: closing the pipe can wait for a write that a stuck child never reads.
		t := time.AfterFunc(killAfter, func() { w.cmd.Process.Kill() })
		w.in.Close()
		<-w.done
		t.Stop()
	})
	<-w.done
}

func (w *Window) write(id string) {
	if writeFrame(w.in, kindID, []byte(id)) != nil {
		return
	}
	for {
		select {
		case <-w.wake:
		case <-w.done:
			return
		case <-w.closing:
			return
		}
		w.mu.Lock()
		// Screen before the frames of its size.
		state := []struct {
			kind byte
			b    []byte
		}{{kindMsg, w.screen}, {kindMsg, w.cursor}, {kindMsg, w.pos}, {kindMsg, w.clip}, {kindConnected, w.up}, {kindDelay, w.delay}}
		w.screen, w.cursor, w.pos, w.clip, w.up, w.delay = nil, nil, nil, nil, nil, nil
		var au []byte
		if len(w.aus) > 0 { // one at a time, so the rest still count against the limit
			au, w.aus = w.aus[0], w.aus[1:]
			if len(w.aus) > 0 {
				signal(w.wake)
			}
		}
		w.mu.Unlock()
		for _, s := range state {
			if s.b != nil && writeFrame(w.in, s.kind, s.b) != nil {
				return
			}
		}
		if au != nil && writeFrame(w.in, kindAU, au) != nil {
			return
		}
	}
}

// read takes the child's output, which is only as trustworthy as what the child has been decoding.
func (w *Window) read(out io.Reader) {
	defer func() {
		w.cmd.Process.Kill() // no-op after a normal exit
		w.cmd.Wait()
		close(w.done)
	}()
	r := bufio.NewReader(out)
	for {
		kind, p, err := readFrame(r, upLimit)
		if err != nil {
			return
		}
		if kind == kindKeyFrame {
			signal(w.kf)
			continue
		}
		m, err := protocol.Unmarshal(p)
		if err != nil {
			return
		}
		if _, clip := m.(protocol.Clipboard); !clip && !protocol.FromViewer(m) {
			return
		}
		select {
		case w.msgs <- m:
		case <-w.closing:
			return
		}
	}
}
