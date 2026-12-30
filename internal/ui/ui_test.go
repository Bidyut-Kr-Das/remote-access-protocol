package ui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
)

type harness struct {
	*app
	st    State
	now   time.Time
	calls []string
}

func newHarness() *harness {
	h := &harness{now: time.Unix(1000, 0), st: State{
		ID: "482915307", Password: "m7kq-2xvd", Sharing: true, TS: TSConnected, Account: "you@example.com",
	}}
	log := func(s ...any) { h.calls = append(h.calls, strings.TrimSpace(fmt.Sprintln(s...))) }
	h.app = newApp(Actions{
		NewPassword: func() { log("new") },
		SetSharing:  func(on bool) { log("share", on) },
		Kick:        func() { log("kick") },
		Connect:     func(id, pw string) { log("connect", id, pw) },
		Cancel:      func() { log("cancel") },
		SignIn:      func() { log("signin") },
		SignOut:     func() { log("signout") },
		Rename:      func(id, name string) { log("rename", id, name) },
		Remove:      func(id string) { log("remove", id) },
		Copy:        func(s string) { log("copy", s) },
	})
	h.send(input{})
	return h
}

func (h *harness) send(in input) {
	h.now = h.now.Add(time.Second)
	in.focused = true
	h.update(h.st, in, h.now)
}

func (h *harness) press(k ebiten.Key) { h.send(input{keys: []ebiten.Key{k}}) }
func (h *harness) ctrl(k ebiten.Key)  { h.send(input{keys: []ebiten.Key{k}, ctrl: true}) }
func (h *harness) typeText(s string)  { h.send(input{chars: []rune(s)}) }
func (h *harness) tabTo(t *testing.T, id string) {
	t.Helper()
	for range 30 {
		if h.focus == id {
			return
		}
		h.press(ebiten.KeyTab)
	}
	t.Fatalf("%q is not reachable with Tab", id)
}

func (h *harness) click(t *testing.T, id string) {
	t.Helper()
	w := h.widget(id)
	if w == nil {
		t.Fatalf("no widget %q", id)
	}
	x, y := w.r.x+w.r.w/2, w.r.y+w.r.h/2
	h.send(input{x: x, y: y, pressed: true, down: true})
	h.send(input{x: x, y: y, released: true})
}

func (h *harness) want(t *testing.T, calls ...string) {
	t.Helper()
	if !slices.Equal(h.calls, calls) {
		t.Fatalf("calls %q, want %q", h.calls, calls)
	}
	h.calls = nil
}

func (h *harness) order() (ids []string) {
	for _, w := range h.widgets {
		ids = append(ids, w.id)
	}
	return ids
}

func TestTabOrder(t *testing.T) {
	h := newHarness()
	want := []string{"share", "copyID", "new", "copyPass", "ts", "tab.form", "tab.list", "to", "pw", "eye", "go"}
	if got := h.order(); !slices.Equal(got, want) {
		t.Fatalf("order %q", got)
	}
	h.send(input{keys: []ebiten.Key{ebiten.KeyTab}, shift: true})
	if h.focus != "go" {
		t.Fatalf("Shift+Tab from nothing focused %q", h.focus)
	}
}

func TestEnterIDAndPassword(t *testing.T) {
	h := newHarness()
	h.paste = func() string { return " 305 771-846\r\n" }
	h.tabTo(t, "to")
	h.press(ebiten.KeyEnter)
	if h.localMsg == "" {
		t.Fatal("empty form was not explained")
	}
	h.ctrl(ebiten.KeyV)
	if h.to.String() != "305771846" || h.focus != "pw" || h.localMsg != "" {
		t.Fatalf("to %q focus %q msg %q", h.to.String(), h.focus, h.localMsg)
	}
	h.typeText("p4wn-8tzc")
	h.press(ebiten.KeyEnter)
	h.want(t, "connect 305771846 p4wn-8tzc")
}

func TestEditing(t *testing.T) {
	f := &field{max: 5}
	f.set("abc")
	f.move(1)
	f.insert("XY\tZ") // tab dropped, and only two fit
	if f.String() != "aXYbc" || f.caret != 3 {
		t.Fatal(f.String(), f.caret)
	}
	f.erase(false)
	f.erase(true)
	if f.String() != "aXc" {
		t.Fatal(f.String())
	}
	f.sel = true
	f.insert("q")
	if f.String() != "q" || f.erase(true) {
		t.Fatal(f.String())
	}

	h := newHarness()
	h.tabTo(t, "pw")
	h.typeText("abc")
	h.press(ebiten.KeyHome)
	h.typeText("z")
	h.press(ebiten.KeyEnd)
	h.press(ebiten.KeyArrowLeft)
	h.press(ebiten.KeyBackspace)
	if h.pw.String() != "zac" {
		t.Fatal(h.pw.String())
	}
	h.ctrl(ebiten.KeyA)
	h.press(ebiten.KeyDelete)
	if h.pw.String() != "" {
		t.Fatal(h.pw.String())
	}
}

func TestFailedThenCancelThenSuccess(t *testing.T) {
	h := newHarness()
	h.to.set("305771846")
	h.pw.set("nope")
	h.tab = "list"
	h.st.Phase, h.st.Fault, h.st.Target = Failed, TooManyTries, "305771846"
	h.send(input{})
	if h.tab != "form" || h.lastMsg != faultText[TooManyTries] || h.pw.String() != "nope" {
		t.Fatal(h.tab, h.lastMsg)
	}
	h.tabTo(t, "pw")
	h.press(ebiten.KeyEnd)
	h.typeText("x")
	if !h.dismissed {
		t.Fatal("typing did not clear the banner")
	}

	h.st.Phase = Checking
	h.send(input{})
	if got := h.order(); !slices.Equal(got, []string{"share", "copyID", "new", "copyPass", "ts", "cancel"}) {
		t.Fatalf("while connecting: %q", got)
	}
	h.click(t, "cancel")
	h.want(t, "cancel")
	h.st.Phase = Idle
	h.send(input{})
	if h.pw.String() == "" {
		t.Fatal("cancel lost the password")
	}

	for _, p := range []Phase{Checking, Idle} {
		h.st.Phase = p
		h.send(input{})
	}
	if h.pw.String() != "" {
		t.Fatal("password kept after connecting")
	}
}

func TestSignOutAsksFirst(t *testing.T) {
	h := newHarness()
	h.click(t, "ts")
	if h.focus != "keep" || !slices.Equal(h.order(), []string{"keep", "signout"}) {
		t.Fatal(h.focus, h.order())
	}
	h.press(ebiten.KeyEscape)
	if h.ask || h.focus != "ts" {
		t.Fatal("Escape did not close")
	}
	h.press(ebiten.KeyEnter)
	h.press(ebiten.KeySpace) // the focused choice is "stay"
	h.want(t)
	h.click(t, "ts")
	h.click(t, "signout")
	h.want(t, "signout")
}

func TestRename(t *testing.T) {
	h := newHarness()
	h.st.Saved = []Saved{{"305771846", "Office PC"}, {"739204118", ""}}
	h.click(t, "tab.list")
	h.click(t, "rename:305771846")
	h.ctrl(ebiten.KeyA)
	h.typeText("  Desk ")
	h.press(ebiten.KeyEnter)
	h.want(t, "rename 305771846 Desk")

	h.click(t, "rename:739204118")
	h.typeText("never")
	h.press(ebiten.KeyEscape)
	h.want(t)

	h.click(t, "rename:739204118")
	h.typeText("Home")
	h.send(input{x: 600, y: 480, pressed: true}) // blur
	h.want(t, "rename 739204118 Home")

	h.click(t, "remove:739204118")
	h.want(t, "remove 739204118")
	h.click(t, "use:305771846")
	if h.tab != "form" || h.focus != "pw" || h.to.String() != "305771846" {
		t.Fatal(h.tab, h.focus, h.to.String())
	}
}

func TestLeftPane(t *testing.T) {
	h := newHarness()
	h.click(t, "copyID")
	h.click(t, "copyPass")
	h.click(t, "new")
	h.click(t, "share")
	h.want(t, "copy 482 915 307", "copy m7kq-2xvd", "new", "share false")

	h.st.Peer = &Peer{ID: "614220958", Since: h.now, Delay: 24 * time.Millisecond}
	h.send(input{})
	if h.widget("share") != nil || h.history[23] != 24 {
		t.Fatal("viewer pane", h.history)
	}
	h.click(t, "kick")
	h.want(t, "kick")

	h.st.Peer, h.st.TS = nil, TSSignedOut
	h.send(input{})
	if h.widget("ts") != nil || h.widget("go") != nil {
		t.Fatal("signed out still offers", h.order())
	}
	h.click(t, "signin")
	h.want(t, "signin")
	h.to.set("305771846")
	h.pw.set("x")
	h.tabTo(t, "pw")
	h.press(ebiten.KeyEnter)
	h.want(t)
}

// The idle window must have nothing left to redraw.
func TestSettles(t *testing.T) {
	h := newHarness()
	for range 3 {
		h.send(input{})
	}
	if h.busy || !h.wakeAt.IsZero() {
		t.Fatal("idle window still redraws", h.busy, h.wakeAt)
	}
	h.st.TS = TSOffline
	h.send(input{})
	if h.wakeAt.IsZero() {
		t.Fatal("pulse does not redraw")
	}
}
