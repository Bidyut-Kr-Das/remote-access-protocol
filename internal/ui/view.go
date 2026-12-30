package ui

import (
	"fmt"
	"image/color"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
)

var (
	colBg, colPanel, colCard, colLine  = rgb(0x1b1d21), rgb(0x25282e), rgb(0x31353d), rgb(0x484d58)
	colText, colMuted                  = rgb(0xf1f2f4), rgb(0xb0b5bf)
	colAccent, colAccent2, colOnAccent = rgb(0x5cc8e0), rgb(0x7fd6ea), rgb(0x06232b)
	colShared, colBad, colGreen, white = rgb(0x17606f), rgb(0xff7d7d), rgb(0x2fae7c), rgb(0xffffff)
)

const (
	left     = 370.0
	formX    = left + 44
	formW    = width - left - 88
	paneTop  = 80.0
	stripTop = height - 72.0
)

var faultText = map[Fault]string{
	WrongPassword: "Wrong password. Check it with the other person and try again.",
	PCOffline:     "That PC is offline. Open RAP on it, then try again.",
	PCBusy:        "Someone else is connected to that PC. Try again when they disconnect.",
	TooManyTries:  "Too many wrong passwords. Wait a minute, then try again.",
	ConnectFailed: "Could not connect. Check the internet on both PCs, then try again.",
}

type input struct {
	x, y                    float64
	down, pressed, released bool
	chars                   []rune
	keys                    []ebiten.Key
	shift, ctrl, focused    bool
}

type widget struct {
	id    string
	r     rect
	click func()
	f     *field
}

type app struct {
	act    Actions
	paste  func() string
	motion bool

	st      State
	now     time.Time
	widgets []widget
	tweens  map[string]*tween
	busy    bool      // something is animating
	wakeAt  time.Time // next time the picture changes by itself

	mouseX, mouseY float64
	focused        bool // the window has the keyboard
	focus, press   string
	hover          string
	hoverText      bool
	ring           bool // focus came from the keyboard
	blinkFrom      time.Time

	tab               string
	to, pw, name      field
	reveal, ask       bool
	editing           string // ID of the saved PC being renamed
	localMsg, lastMsg string
	dismissed         bool // the failure banner was answered by typing
	cancelled         bool
	step              int
	target            string
	turns             int
	copied            map[string]time.Time

	history  [24]float64
	sampleAt time.Time
	since    time.Time
	peerName string
}

func newApp(act Actions) *app {
	return &app{
		act: act, tab: "form", motion: true, focused: true,
		tweens: map[string]*tween{}, copied: map[string]time.Time{},
		to: field{max: 9, digit: true}, pw: field{max: 64}, name: field{max: 30},
		paste: func() string { return "" },
	}
}

type tween struct {
	from, to float64
	start    time.Time
	dur      time.Duration
}

// ease is the mock-up's cubic-bezier(.22,.8,.24,1).
func ease(x float64) float64 {
	bez := func(t, a, b float64) float64 { u := 1 - t; return 3*u*u*t*a + 3*u*t*t*b + t*t*t }
	lo, hi := 0.0, 1.0
	for range 20 {
		if m := (lo + hi) / 2; bez(m, .22, .24) < x {
			lo = m
		} else {
			hi = m
		}
	}
	return bez(lo, .8, 1)
}

// tw returns the current value of a transition towards target. A new key starts settled.
func (a *app) tw(key string, target float64, seconds, delay float64) float64 {
	t := a.tweens[key]
	if t == nil {
		t = &tween{from: target, to: target}
		a.tweens[key] = t
	}
	value := func() float64 {
		if !a.motion || t.dur == 0 {
			return t.to
		}
		p := float64(a.now.Sub(t.start)) / float64(t.dur)
		if p >= 1 {
			return t.to
		}
		a.busy = true
		if p <= 0 {
			return t.from
		}
		return t.from + (t.to-t.from)*ease(p)
	}
	if t.to != target {
		t.from = value()
		t.to, t.dur = target, time.Duration(seconds*float64(time.Second))
		t.start = a.now.Add(time.Duration(delay * float64(time.Second)))
	}
	return value()
}

func flag(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// pane fades and slides the panes that replace each other.
func (a *app) pane(c *canvas, key string, on bool) *canvas {
	var o, y float64
	if on {
		o, y = a.tw(key+".o", 1, .32, .1), a.tw(key+".y", 0, .45, .06)
	} else {
		o, y = a.tw(key+".o", 0, .22, 0), a.tw(key+".y", 14, .38, 0)
	}
	return c.faded(o, y)
}

func (a *app) wake(t time.Time) {
	if a.wakeAt.IsZero() || t.Before(a.wakeAt) {
		a.wakeAt = t
	}
}

func connecting(p Phase) bool { return p == Finding || p == Checking || p == Starting }

func nice(id string) string {
	var b strings.Builder
	for i, r := range id {
		if i > 0 && i%3 == 0 {
			b.WriteByte(' ')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// update takes a new state and this tick's input.
func (a *app) update(st State, in input, now time.Time) {
	prev := a.st
	a.st, a.now = st, now
	a.mouseX, a.mouseY, a.focused = in.x, in.y, in.focused
	a.stateChanged(prev)
	a.relayout()

	if in.pressed {
		a.press, a.ring, a.blinkFrom = "", false, now
		w := a.at(in.x, in.y)
		if w == nil {
			a.focus = ""
		} else {
			a.press, a.focus = w.id, w.id
			if w.f != nil {
				w.f.move(caretAt(w, a.shown(w.f), in.x))
			}
		}
		a.relayout()
	}
	if in.released {
		if w := a.at(in.x, in.y); w != nil && w.id == a.press && w.click != nil {
			w.click()
		}
		a.press = ""
		a.relayout()
	}
	for _, k := range in.keys {
		a.blinkFrom = now
		a.key(k, in.shift, in.ctrl)
		a.relayout()
	}
	if len(in.chars) > 0 && !in.ctrl {
		if w := a.widget(a.focus); w != nil && w.f != nil {
			a.blinkFrom = now
			a.typed(w.f, func() bool { return w.f.insert(string(in.chars)) })
			a.relayout()
		}
	}

	if a.editing != "" && a.focus != "name" {
		a.commitName()
		a.relayout()
	}
	a.hover, a.hoverText = "", false
	if w := a.at(in.x, in.y); w != nil {
		a.hover, a.hoverText = w.id, w.f != nil
	}
	a.relayout()
}

func (a *app) stateChanged(prev State) {
	st := a.st
	if st.Phase == Failed && prev.Phase != Failed {
		a.commitName()
		a.tab, a.localMsg, a.dismissed = "form", "", false
		if len(a.to.text) == 0 {
			a.to.set(st.Target)
		}
	}
	if connecting(st.Phase) {
		a.step = int(st.Phase - Finding)
		a.target = st.Target
		if !connecting(prev.Phase) {
			a.commitName()
			a.cancelled, a.localMsg = false, ""
		}
	} else if connecting(prev.Phase) && st.Phase == Idle && !a.cancelled {
		// Connected: the password is not kept around. Starting may never be seen.
		a.step, a.reveal = 3, false
		clear(a.pw.text)
		a.pw.set("")
	}
	if st.TS != TSConnected {
		a.ask = false
	}
	if a.editing != "" && !slices.ContainsFunc(st.Saved, func(s Saved) bool { return s.ID == a.editing }) {
		a.editing = ""
	}
	if p := st.Peer; p != nil {
		if !p.Since.Equal(a.since) || p.ID+p.Name != a.peerName {
			a.since, a.peerName = p.Since, p.ID+p.Name
			a.history, a.sampleAt = [24]float64{}, time.Time{}
		}
		if !a.now.Before(a.sampleAt) {
			copy(a.history[:], a.history[1:])
			a.history[23] = float64(p.Delay.Milliseconds())
			// Sample on the clock's own seconds, so one redraw serves both.
			a.sampleAt = a.now.Add(time.Second - max(a.now.Sub(p.Since), 0)%time.Second)
		}
	}
}

func (a *app) relayout() { a.layout(&canvas{s: 1, alpha: 1}) }

// at returns the topmost widget under the pointer.
func (a *app) at(x, y float64) *widget {
	for i := len(a.widgets) - 1; i >= 0; i-- {
		if a.widgets[i].r.has(x, y) {
			return &a.widgets[i]
		}
	}
	return nil
}

func (a *app) widget(id string) *widget {
	for i := range a.widgets {
		if a.widgets[i].id == id {
			return &a.widgets[i]
		}
	}
	return nil
}

func (a *app) key(k ebiten.Key, shift, ctrl bool) {
	w := a.widget(a.focus)
	switch k {
	case ebiten.KeyTab:
		n := len(a.widgets)
		if n == 0 {
			return
		}
		i := slices.IndexFunc(a.widgets, func(w widget) bool { return w.id == a.focus })
		switch {
		case shift && i <= 0:
			i = n - 1
		case shift:
			i--
		default:
			i = (i + 1) % n
		}
		a.focus, a.ring = a.widgets[i].id, true
		if f := a.widgets[i].f; f != nil {
			f.move(len(f.text))
			f.sel = len(f.text) > 0
		}
	case ebiten.KeyEscape:
		if a.ask {
			a.ask, a.focus, a.ring = false, "ts", true
		} else if a.editing != "" {
			a.focus, a.ring = "rename:"+a.editing, true
			a.editing = ""
		}
	case ebiten.KeyEnter, ebiten.KeyNumpadEnter:
		switch {
		case w == nil:
		case w.id == "name":
			a.focus, a.ring = "rename:"+a.editing, true
			a.commitName()
		case w.f != nil:
			a.submit()
		case w.click != nil:
			a.ring = true
			w.click()
		}
	case ebiten.KeySpace:
		if w != nil && w.f == nil && w.click != nil {
			a.ring = true
			w.click()
		}
	default:
		if w == nil || w.f == nil {
			return
		}
		f := w.f
		switch k {
		case ebiten.KeyBackspace:
			a.typed(f, func() bool { return f.erase(false) })
		case ebiten.KeyDelete:
			a.typed(f, func() bool { return f.erase(true) })
		case ebiten.KeyHome:
			f.move(0)
		case ebiten.KeyEnd:
			f.move(len(f.text))
		case ebiten.KeyArrowLeft:
			if f.sel {
				f.move(0)
			} else {
				f.move(f.caret - 1)
			}
		case ebiten.KeyArrowRight:
			if f.sel {
				f.move(len(f.text))
			} else {
				f.move(f.caret + 1)
			}
		case ebiten.KeyA:
			if ctrl {
				f.sel = len(f.text) > 0
			}
		case ebiten.KeyV:
			if ctrl {
				a.typed(f, func() bool { return f.insert(a.paste()) })
			}
		}
	}
}

// typed applies an edit and does what typing does besides changing the text.
func (a *app) typed(f *field, edit func() bool) {
	if !edit() || f == &a.name {
		return
	}
	a.localMsg, a.dismissed = "", true
	if f == &a.to && len(f.text) == 9 {
		a.focus = "pw"
		a.pw.move(len(a.pw.text))
		a.pw.sel = len(a.pw.text) > 0
	}
}

func (a *app) submit() {
	switch {
	case a.st.TS != TSConnected || connecting(a.st.Phase):
	case len(a.to.text) < 9:
		a.focus, a.localMsg = "to", "Enter the 9-digit ID shown on the other PC."
	case len(a.pw.text) == 0:
		a.focus, a.localMsg = "pw", "Enter the password shown on the other PC."
	default:
		a.localMsg, a.cancelled = "", false
		a.act.Connect(a.to.String(), a.pw.String())
	}
}

func (a *app) commitName() {
	if a.editing != "" {
		a.act.Rename(a.editing, strings.TrimSpace(a.name.String()))
		a.editing = ""
	}
}

// shown is what a field displays.
func (a *app) shown(f *field) string {
	if f == &a.pw && !a.reveal {
		return strings.Repeat("•", len(f.text))
	}
	return f.String()
}

// button registers a clickable area and reports its animated hover and press amounts.
func (a *app) button(id string, r rect, click func()) (hover, press float64) {
	a.widgets = append(a.widgets, widget{id: id, r: r, click: click})
	return a.tw("hover."+id, flag(a.hover == id), .18, 0), a.tw("press."+id, flag(a.press == id), .12, 0)
}

func (a *app) focusRing(c *canvas, id string, r rect, radius float64, clr color.NRGBA) {
	if a.focus == id && a.ring {
		c.border(r.grow(4), radius+4, 2, clr)
	}
}

// big is a full-width button. id "" draws it without making it clickable.
func (a *app) big(c *canvas, id string, r rect, label string, bg, over, fg color.NRGBA, ringColor color.NRGBA, click func()) {
	var h, p float64
	if id != "" {
		h, p = a.button(id, r, click)
	}
	s := r.scaled(1 - .015*p)
	c.box(s, 10, mix(bg, over, h))
	c.centered(label, s, style{size: 15, weight: semi}, fg)
	a.focusRing(c, id, s, 10, ringColor)
}

// iconButton is the 38px square button.
func (a *app) iconButton(c *canvas, on bool, id string, x, y float64, i icon, clr, over, ringColor color.NRGBA, turn float64, click func()) {
	r := rect{x, y, 38, 38}
	var h, p float64
	if on {
		h, p = a.button(id, r, click)
	}
	c.box(r, 9, fade(white, .15*h))
	size := 20 * (1 - .12*p)
	if until, ok := a.copied[id]; ok && a.now.Before(until) {
		a.wake(until)
		c.icon(iconCheck, x+19, y+19, size, 1.75, 0, rgb(0x5fe3a8))
	} else {
		c.icon(i, x+19, y+19, size, 1.75, turn, mix(clr, over, h))
	}
	a.focusRing(c, id, r, 9, ringColor)
}

// layout draws the whole window and records what can be clicked, in Tab order.
func (a *app) layout(c *canvas) {
	a.widgets, a.busy, a.wakeAt = a.widgets[:0], false, time.Time{}
	c.box(rect{0, 0, width, height}, 0, colBg)
	a.thisPC(c)
	a.connect(c)
	a.dialog(c)
	if a.focus != "" && a.widget(a.focus) == nil {
		a.focus = ""
	}
}

func (a *app) thisPC(c *canvas) {
	st := a.st
	sharedPane := st.Peer != nil && st.TS != TSSignedOut && st.TS != TSSigningIn
	outPane := st.TS == TSSignedOut || st.TS == TSSigningIn
	offPane := !outPane && !sharedPane && !st.Sharing
	ready := !outPane && !offPane && !sharedPane

	hi := a.tw("shared", flag(sharedPane), .45, 0)
	c.box(rect{0, 0, left, height}, 0, mix(colPanel, colShared, hi))
	c.text("This PC", 28, 29, 26, style{size: 20, weight: semi}, colText)

	if !sharedPane && !outPane {
		st14 := style{size: 14}
		tw := textWidth("Sharing", st14)
		// The mock-up's button keeps the browser's own 1px 6px padding.
		r := rect{left - 28 - 6 - 42 - 10 - tw - 6, 29, tw + 64, 26}
		a.button("share", r, func() { a.act.SetSharing(!a.st.Sharing) })
		on := a.tw("toggle", flag(st.Sharing), .3, 0)
		c.text("Sharing", r.x+6, 30, 24, st14, colText)
		c.box(rect{left - 76, 30, 42, 24}, 12, mix(colLine, rgb(0x23b57f), on))
		c.dot(left-76+12+18*on, 42, 9, white)
		a.focusRing(c, "share", r, 4, colText)
	}

	const x, w = 28.0, left - 56
	small := style{size: 13}

	// This PC's ID and password.
	if p := a.pane(c, "p.ready", ready); !p.off() || ready {
		card := rect{x, paneTop, w, 90.25 + 80} // two rows and the rule between them
		p.box(card, 12, mix(colCard, rgb(0x31353d), hi))
		p.line(x, paneTop+90.25, w, 1, colLine)
		id, pass := nice(st.ID), st.Password
		if id == "" {
			id = "··· ··· ···"
		}
		if pass == "" {
			pass = "····-····"
		}
		p.text("ID", x+20, paneTop+16, 19.5, small, colMuted)
		p.text(id, x+20, paneTop+35.5, 38.75, style{31, semi, true}, colText)
		y := paneTop + 90.25 + 1
		p.text("Password", x+20, y+16, 19.5, small, colMuted)
		p.clip(rect{x, y, w - 16 - 80, 79}).text(pass, x+20, y+35.5, 27.5, style{22, medium, true}, colText)
		bx := x + w - 16 - 38
		a.iconButton(p, ready && st.ID != "", "copyID", bx, paneTop+26, iconCopy, colText, colText, colText, 0, func() { a.copy("copyID", nice(a.st.ID)) })
		turn := a.tw("turn", float64(a.turns)*2*math.Pi, .5, 0)
		a.iconButton(p, ready, "new", bx-42, y+20, iconRefresh, colText, colText, colText, turn, func() { a.turns++; a.act.NewPassword() })
		a.iconButton(p, ready && st.Password != "", "copyPass", bx, y+20, iconCopy, colText, colText, colText, 0, func() { a.copy("copyPass", a.st.Password) })
	}

	note := style{size: 17}
	paragraph := func(p *canvas, s string) float64 {
		y := paneTop
		for _, l := range wrap(s, note, w) {
			p.text(l, x, y, 25.5, note, colText)
			y += 25.5
		}
		return y
	}
	if p := a.pane(c, "p.out", outPane); !p.off() || outPane {
		y := paragraph(p, "Sign in to Tailscale to get this PC's ID and connect to others.")
		id := ""
		if outPane {
			id = "signin"
		}
		a.big(p, id, rect{x, y + 16, w, 48}, "Sign in to Tailscale", colText, mix(colText, rgb(0), .1), colBg, colText, func() { a.act.SignIn() })
	}
	if p := a.pane(c, "p.off", offPane); !p.off() {
		paragraph(p, "Sharing is off. Nobody can connect to this PC until you turn it on.")
	}
	a.viewer(a.pane(c, "p.shared", sharedPane), sharedPane, x, w)
	a.tailscale(c, hi)
}

func (a *app) viewer(p *canvas, on bool, x, w float64) {
	if p.off() && !on {
		return
	}
	// The last viewer stays on screen while the pane fades out.
	peer := a.st.Peer
	who := a.peerName
	if peer != nil {
		if who = nice(peer.ID); who == "" {
			who = peer.Name
		}
	}
	big := style{31, semi, true}
	p.text(ellipsis(who, big, w), x, paneTop, 40.3, big, colText)
	p.text("can see and control this PC", x, paneTop+40.3, 22.5, style{size: 15}, colText)

	clock, ms := "00:00", "0"
	if peer != nil {
		sec := int(max(a.now.Sub(peer.Since), 0).Seconds())
		clock = fmt.Sprintf("%02d:%02d", sec/60, sec%60)
		ms = fmt.Sprint(peer.Delay.Milliseconds())
		if on {
			a.wake(a.sampleAt)
		}
	}
	top := paneTop + 40.3 + 22.5 + 20
	half := (w - 10) / 2
	for i, m := range [2][2]string{{clock, "Connected"}, {ms + " ms", "Delay"}} {
		bx := x + float64(i)*(half+10)
		p.box(rect{bx, top, half, 70}, 10, fade(rgb(0), .24))
		p.text(m[0], bx+14, top+11, 28.5, style{19, semi, true}, white)
		p.text(m[1], bx+14, top+39.5, 19.5, style{size: 13}, fade(white, .85))
	}
	// 1.5px per millisecond as in the mock-up, scaled down when the link is slower than that fits.
	k := min(1.5, 58/max(slices.Max(a.history[:]), 1))
	bw := (w - 23*4) / 24
	for i, v := range a.history {
		h := a.tw(fmt.Sprint("bar", i), max(v*k, 2), .4, 0)
		p.box(rect{x + float64(i)*(bw+4), top + 70 + 18 + 58 - h, bw, h}, 2, fade(white, .79))
	}
	id := ""
	if on {
		id = "kick"
	}
	a.big(p, id, rect{x, stripTop - 16 - 48, w, 48}, "Disconnect them", colText, mix(colText, rgb(0), .1), colBg, colText, func() { a.act.Kick() })
}

func (a *app) tailscale(c *canvas, hi float64) {
	st := a.st
	name, status, clr := "Tailscale", "", rgb(0x6fdcaa)
	amber, red := rgb(0xffcb66), rgb(0xffa3a3)
	wait := false
	switch st.TS {
	case TSStarting:
		status, clr, wait = "Starting Tailscale", amber, true
	case TSSignedOut:
		status, clr = "Signed out", red
	case TSSigningIn:
		status, clr, wait = "Finish signing in with your browser", amber, true
	case TSOffline:
		status, clr, wait = "Tailscale offline, trying again", amber, true
		if st.Account != "" {
			name = st.Account
		}
	case TSConnected:
		status = "Tailscale connected"
		if st.Account != "" {
			name = st.Account
		}
		clr = mix(clr, rgb(0xc9f7e1), hi)
	}
	c.box(rect{0, stripTop, left, 72}, 0, fade(rgb(0), .15))
	c.line(0, stripTop, left, 1, mix(colLine, mix(colShared, white, .2), hi))

	// The logo is a 3x3 grid; the middle row and the bottom centre are its bright dots.
	const ly = stripTop + 1 + 35.5 - 17
	out := a.tw("tsout", flag(st.TS == TSSignedOut), .4, 0)
	t := float64(a.now.UnixMilli()%1_200_000) / 1000
	for row := range 3 {
		for col := range 3 {
			o := .28
			if row == 1 || row == 2 && col == 1 {
				o = 1 - .72*out
			}
			if wait && a.motion {
				phase := math.Mod(t-float64(row+col)*.12+1.2, 1.2) / .6
				o = .2 + .8*(1-math.Abs(1-phase))
			}
			c.dot(28+5+12*float64(col), ly+5+12*float64(row), 4.4, fade(colText, o))
		}
	}
	if wait && a.motion {
		a.wake(a.now.Add(100 * time.Millisecond)) // shortcut: 10 fps keeps the full redraw cheap; redraw only the logo if it matters
	}

	connected := st.TS == TSConnected
	tw := left - 18 - 76
	if connected {
		tw -= 38 + 14
	}
	nameStyle := style{size: 15, weight: medium}
	c.text(ellipsis(name, nameStyle, tw), 76, stripTop+16.25, 21, nameStyle, colText)
	c.text(status, 76, stripTop+37.25, 19.5, style{size: 13}, clr)
	if connected {
		a.iconButton(c, true, "ts", left-18-38, stripTop+17.5, iconSwitch, colText, colText, colText, 0, func() {
			a.ask, a.focus, a.ring = true, "keep", true
		})
	}
}

func (a *app) copy(id, text string) {
	a.act.Copy(text)
	a.copied[id] = a.now.Add(1300 * time.Millisecond)
}

func (a *app) connect(c *canvas) {
	busy := connecting(a.st.Phase)

	// Tabs.
	tabs := c.faded(a.tw("tabs", flag(!busy), .25, 0), 0)
	tabStyle := style{size: 17, weight: semi}
	x := formX
	tabs.line(formX, 66.5, formW, 1, colLine)
	for _, t := range [2][2]string{{"form", "Connect"}, {"list", "Saved PCs"}} {
		id := "tab." + t[0]
		r := rect{x, 28, textWidth(t[1], tabStyle), 38.5}
		var h float64
		if !busy {
			h, _ = a.button(id, r, func() { a.tab = t[0] })
		}
		sel := a.tab == t[0]
		tabs.text(t[1], x, 30, 25.5, tabStyle, mix(colMuted, colText, max(a.tw(id+".sel", flag(sel), .2, 0), h)))
		line := a.tw(id+".line", flag(sel), .32, 0)
		tabs.box(rect{x + r.w*(1-line)/2, 65.5, r.w * line, 2}, 0, colAccent)
		a.focusRing(tabs, id, r, 2, colAccent)
		x += r.w + 26
	}

	formOn := !busy && a.tab == "form"
	if p := a.pane(c, "q.form", formOn); !p.off() || formOn {
		a.form(p, formOn)
	}
	listOn := !busy && a.tab == "list"
	if p := a.pane(c, "q.list", listOn); !p.off() || listOn {
		a.list(p, listOn)
	}
	if p := a.pane(c, "q.steps", busy); !p.off() || busy {
		a.steps(p, busy)
	}
}

func (a *app) caretOn() bool {
	if !a.focused {
		return false
	}
	const blink = 530 * time.Millisecond
	d := max(a.now.Sub(a.blinkFrom), 0)
	a.wake(a.now.Add(blink - d%blink))
	return d/blink%2 == 0
}

func glow(c *canvas, r rect, radius float64, clr color.NRGBA) {
	c.border(r.grow(3), radius+3, 3, fade(clr, .28))
}

// textBox draws the text, selection and caret of a field inside r, scrolled to keep the caret in view.
func (a *app) textBox(c *canvas, f *field, focused bool, r rect, st style) {
	s := []rune(a.shown(f))
	caret := textWidth(string(s[:f.caret]), st)
	x := r.x - max(caret-r.w+2, 0)
	in := c.clip(rect{r.x - 1, r.y, r.w + 2, r.h})
	if focused && f.sel {
		in.box(rect{x, r.y + (r.h-st.size*1.3)/2, textWidth(string(s), st), st.size * 1.3}, 2, fade(colAccent, .35))
	}
	in.text(string(s), x, r.y, r.h, st, colText)
	if focused && !f.sel && a.caretOn() {
		in.line(x+caret, r.y+(r.h-st.size*1.25)/2, 1, st.size*1.25, colText)
	}
}

// caretAt finds the gap between characters nearest to the pointer.
func caretAt(w *widget, shown string, px float64) int {
	n := len([]rune(shown))
	if w.id == "to" {
		return n
	}
	st, x := style{size: 18, weight: medium}, w.r.x+17.5
	if w.id == "name" {
		st, x = style{size: 15, weight: medium}, w.r.x+11.5
	}
	r := []rune(shown)
	for i := range n {
		if px < x+(textWidth(string(r[:i]), st)+textWidth(string(r[:i+1]), st))/2 {
			return i
		}
	}
	return n
}

func (a *app) form(p *canvas, on bool) {
	st := a.st
	label := style{size: 14, weight: medium}
	failed := st.Phase == Failed
	msg := a.localMsg
	fault := NoFault
	if failed && !a.dismissed {
		if fault = st.Fault; fault == NoFault {
			fault = ConnectFailed
		}
		if msg == "" {
			msg = faultText[fault]
		}
	}

	// ID in three groups of three.
	p.text("Their ID", formX, 91.5, 21, label, colText)
	seg := rect{formX, 119.5, formW, 62}
	focused := on && a.focus == "to"
	if on {
		a.widgets = append(a.widgets, widget{id: "to", r: seg, f: &a.to})
	}
	digits := a.to.String()
	cur := min(a.to.caret/3, 2)
	bw := (formW - 20) / 3
	num := style{27, semi, true}
	const spacing = 27 * .04
	for i := range 3 {
		g := digits[min(i*3, len(digits)):min(i*3+3, len(digits))]
		full := a.tw(fmt.Sprint("seg", i), flag(len(g) == 3), .2, 0)
		r := rect{formX + float64(i)*(bw+10), seg.y, bw, seg.h}
		edge := mix(colLine, colCard, full)
		p.box(r, 10, fade(colCard, full))
		if focused && a.to.sel {
			p.box(r, 10, fade(colAccent, .25))
		}
		if focused && i == cur {
			glow(p, r, 10, colAccent)
			edge = colAccent
		}
		clr := mix(colText, colAccent, full)
		if fault == PCOffline {
			edge, clr = colBad, mix(colText, rgb(0xffb3b3), full)
		}
		p.border(r, 10, 1.5, edge)
		x := r.x + (r.w-textWidth(g, num)-spacing*float64(len(g)))/2
		for j, d := range g {
			if focused && !a.to.sel && a.to.caret < len(digits) && a.to.caret == i*3+j && a.caretOn() {
				p.line(x-1, r.y+16, 1, 30, colText)
			}
			x += p.text(string(d), x, r.y, r.h, num, clr) + spacing
		}
	}

	// Password.
	p.text("Their password", formX, 201.5, 21, label, colText)
	box := rect{formX, 229.5, formW, 52}
	focused = on && a.focus == "pw"
	if on {
		a.widgets = append(a.widgets, widget{id: "pw", r: rect{box.x, box.y, box.w - 50, box.h}, f: &a.pw})
	}
	edge := colLine
	if focused {
		glow(p, box, 10, colAccent)
		edge = colAccent
	}
	if fault == WrongPassword {
		edge = colBad
	}
	p.border(box, 10, 1.5, edge)
	a.textBox(p, &a.pw, focused, rect{box.x + 17.5, box.y, box.w - 17.5 - 52, box.h}, style{size: 18, weight: medium})
	a.iconButton(p, on, "eye", box.x+box.w-7-38, box.y+7, iconEye, colMuted, colMuted, colAccent, 0, func() { a.reveal = !a.reveal })

	// The banner unfolds and pushes the button down.
	body := style{size: 14}
	if msg != "" {
		a.lastMsg = msg
	}
	k := a.tw("msg", flag(msg != ""), .35, 0)
	lines := wrap(a.lastMsg, body, formW-28)
	full := 22 + 21*float64(len(lines))
	y := box.y + box.h
	if k > 0 {
		r := rect{formX, y + 16*k, formW, full * k}
		m := p.faded(k, 0)
		m.box(r, 10, rgb(0x5b2230))
		in := m.clip(r)
		for i, l := range lines {
			in.text(l, formX+14, r.y+11+21*float64(i), 21, body, rgb(0xffdde0))
		}
		y += (16 + full) * k
	}

	text := "Connect"
	if failed {
		text = "Try again"
	}
	btn := rect{formX, y + 22, formW, 48}
	switch {
	case st.TS != TSConnected:
		a.big(p, "", btn, text, colCard, colCard, colMuted, colAccent, nil)
	case on:
		a.big(p, "go", btn, text, colAccent, colAccent2, colOnAccent, colAccent, a.submit)
	default:
		a.big(p, "", btn, text, colAccent, colAccent, colOnAccent, colAccent, nil)
	}
}

func (a *app) list(p *canvas, on bool) {
	y := 89.5
	strong := style{size: 17, weight: semi}
	btn := style{size: 15, weight: semi}
	for _, s := range a.st.Saved {
		// A row slides in the first time it is seen.
		key := "row." + s.ID
		if a.tweens[key] == nil {
			a.tw(key, 0, 0, 0)
		}
		k := a.tw(key, 1, .35, 0)
		row := p.faded(k, 8*(1-k))
		row.box(rect{formX, y, formW, 76}, 12, colPanel)
		x := formX + 18.0
		right := formX + formW - 12
		if a.editing == s.ID {
			box := rect{x, y + 20, right - x, 36}
			if on {
				a.widgets = append(a.widgets, widget{id: "name", r: box, f: &a.name})
			}
			row.border(box, 8, 1.5, colAccent)
			st := style{size: 15, weight: medium}
			in := rect{box.x + 11.5, box.y, box.w - 23, box.h}
			if len(a.name.text) == 0 {
				row.text("Name this PC", in.x, in.y, in.h, st, rgb(0x757575))
			}
			a.textBox(row, &a.name, on && a.focus == "name", in, st)
		} else {
			bw := textWidth("Connect", btn) + 32
			use := rect{right - bw, y + 19, bw, 38}
			del := use.x - 10 - 38
			edit := del - 4 - 38
			room := edit - 12 - x
			name, sub := s.Name, nice(s.ID)
			if name == "" {
				name, sub = nice(s.ID), "No name"
			}
			row.text(ellipsis(name, strong, room), x, y+14.75, 25.5, strong, colText)
			row.text(sub, x, y+40.25, 21, style{14, regular, true}, colMuted)
			a.iconButton(row, on, "rename:"+s.ID, edit, y+19, iconEdit, colMuted, colText, colAccent, 0, func() {
				a.commitName()
				a.editing, a.focus, a.blinkFrom = s.ID, "name", a.now
				a.name.set(s.Name)
			})
			a.iconButton(row, on, "remove:"+s.ID, del, y+19, iconRemove, colMuted, colText, colAccent, 0, func() { a.act.Remove(s.ID) })
			id := ""
			if on {
				id = "use:" + s.ID
			}
			a.big(row, id, use, "Connect", colAccent, colAccent2, colOnAccent, colAccent, func() {
				a.to.set(s.ID)
				a.pw.set("")
				a.tab, a.focus, a.localMsg, a.dismissed = "form", "pw", "", true
			})
		}
		y += 86
	}
	note := "PCs you connect to appear here."
	if len(a.st.Saved) > 0 {
		note = "Keeps up to 3 PCs. Passwords are not saved."
		y -= 10
	}
	p.text(note, formX, y+16, 21, style{size: 14}, colMuted)
}

func (a *app) steps(p *canvas, on bool) {
	head := style{20, semi, true}
	p.text("Connecting to "+nice(a.target), formX, 25.5, 26, head, colText)
	for i, label := range [3]string{"Find the PC", "Check the password", "Start the screen"} {
		y := 83.5 + 64*float64(i)
		cy := y + 32
		done := a.tw(fmt.Sprint("done", i), flag(i < a.step), .3, 0)
		if i > 0 {
			line := colLine
			if i-1 < a.step {
				line = colGreen
			}
			p.box(rect{formX + 14, y - 17, 2, 34}, 0, line)
		}
		st, clr := style{size: 16}, mix(colMuted, colText, done)
		p.dot(formX+15, cy, 15, mix(colLine, colGreen, done))
		p.dot(formX+15, cy, 13, mix(colBg, colGreen, done))
		if i == a.step {
			st.weight, clr = semi, colText
			turn := 0.0
			if a.motion && on {
				turn = float64(a.now.UnixMilli()%800) / 800 * 2 * math.Pi
				a.busy = true
			}
			p.arc(formX+15, cy, 14, turn-3*math.Pi/4, turn+math.Pi/4, 2, colAccent)
		}
		if done > 0 {
			p.faded(done, 0).icon(iconCheck, formX+15, cy, 16*(.4+.6*done), 2.6, 0, white)
		}
		p.text(label, formX+46, y+20, 24, st, clr)
	}
	id := ""
	if on {
		id = "cancel"
	}
	a.big(p, id, rect{formX, height - 26 - 48, formW, 48}, "Cancel", colCard, colLine, colText, colAccent, func() {
		a.cancelled = true
		a.act.Cancel()
	})
}

func (a *app) dialog(c *canvas) {
	o := a.tw("ask", flag(a.ask), .2, 0)
	y := a.tw("ask.y", 12*flag(!a.ask), .35, 0)
	if a.ask {
		a.widgets = a.widgets[:0] // everything behind is inert
	} else if o == 0 {
		return
	}
	c.faded(o, 0).box(rect{0, 0, width, height}, 0, fade(rgb(0), .65))

	body := style{size: 15}
	msg := "Nobody can reach this PC, and you can't connect to others, until you sign in again."
	if a.st.Peer != nil {
		msg = "The person viewing this PC will be disconnected. " + msg
	}
	lines := wrap(msg, body, 350)
	h := 24 + 26 + 8 + 22.5*float64(len(lines)) + 22 + 48 + 24 + 2
	box := rect{(width - 400) / 2, (height - h) / 2, 400, h}
	d := c.faded(o, y)
	d.box(box, 14, colPanel)
	d.border(box, 14, 1, colLine)
	x, top := box.x+25, box.y+25
	d.text("Sign out of Tailscale?", x, top, 26, style{size: 20, weight: semi}, colText)
	top += 34
	for _, l := range lines {
		d.text(l, x, top, 22.5, body, colMuted)
		top += 22.5
	}
	keep, out := "", ""
	if a.ask {
		keep, out = "keep", "signout"
	}
	a.big(d, keep, rect{x, top + 22, 170, 48}, "Stay signed in", colCard, colLine, colText, colAccent, func() {
		a.ask, a.focus = false, "ts"
	})
	a.big(d, out, rect{x + 180, top + 22, 170, 48}, "Sign out", rgb(0xc23b4a), rgb(0xa92f3d), white, colAccent, func() {
		a.ask = false
		a.act.SignOut()
	})
}
