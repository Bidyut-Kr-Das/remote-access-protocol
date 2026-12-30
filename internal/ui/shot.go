//go:build uishot

package ui

import (
	"image"
	"image/png"
	"os"
	"path/filepath"
	"time"

	"github.com/hajimehoshi/ebiten/v2"
)

// Shoot is a development tool: it saves a PNG of every state of the mock-up, drawn by the real renderer.
func Shoot(dir string, scale float64) error {
	now := time.Now()
	base := State{ID: "482915307", Password: "m7kq-2xvd", Sharing: true, TS: TSConnected, Account: "you@example.com"}
	saved := []Saved{{"305771846", "Office PC"}, {"739204118", ""}}
	s := &shooter{dir: dir, scale: scale}
	add := func(name string, st func(*State), local func(*app)) {
		state := base
		st(&state)
		a := newApp(Actions{})
		a.motion, a.focused = false, false
		a.update(state, input{x: -1, y: -1}, now)
		if local != nil {
			local(a)
			a.relayout()
		}
		s.names = append(s.names, name)
		s.apps = append(s.apps, a)
	}
	filled := func(a *app) {
		a.to.set("305771846")
		a.pw.set("p4wn-8tzc")
	}
	none := func(*State) {}
	fail := func(f Fault) func(*State) {
		return func(st *State) { st.Phase, st.Fault, st.Target = Failed, f, "305771846" }
	}
	add("ready", none, nil)
	add("connecting", func(st *State) { st.Phase, st.Target = Checking, "305771846" }, filled)
	add("wrong", fail(WrongPassword), filled)
	add("offline", fail(PCOffline), filled)
	add("busy", fail(PCBusy), filled)
	add("toomany", fail(TooManyTries), filled)
	add("shared", func(st *State) {
		st.Peer = &Peer{ID: "614220958", Since: now.Add(-2 * time.Second), Delay: 26 * time.Millisecond}
	}, func(a *app) {
		for i, v := range []float64{29, 23, 19, 26, 28, 21, 21, 28, 26, 19, 23, 29, 23, 19, 26, 28, 21, 20, 28, 27, 19, 23, 29, 26} {
			a.history[i] = v
		}
	})
	add("off", func(st *State) { st.Sharing = false }, nil)
	add("signedout", func(st *State) { st.TS = TSSignedOut }, nil)
	add("tsdown", func(st *State) { st.TS, st.Account = TSOffline, "" }, nil)
	add("starting", func(st *State) { st.TS, st.ID, st.Password = TSStarting, "", "" }, nil)
	add("ready-saved", func(st *State) { st.Saved = saved }, func(a *app) { a.tab = "list" })
	add("saved-empty", none, func(a *app) { a.tab = "list" })
	add("saved-rename", func(st *State) { st.Saved = saved }, func(a *app) {
		a.tab, a.editing, a.focus = "list", "305771846", "name"
		a.name.set("Office PC")
	})
	add("ready-ask", none, func(a *app) { a.ask, a.focus, a.ring = true, "keep", true })
	add("focus", none, func(a *app) {
		filled(a)
		a.pw.set("p4wn")
		a.focus, a.focused, a.blinkFrom = "pw", true, now
		a.reveal = true
	})
	add("focus-id", none, func(a *app) {
		a.to.set("30577")
		a.focus = "to"
	})
	add("focus-ring", none, func(a *app) { a.focus, a.ring = "share", true })
	ebiten.SetWindowSize(width/2, height/2)
	ebiten.SetWindowTitle("RAP screenshots")
	return ebiten.RunGame(s)
}

type shooter struct {
	dir   string
	scale float64
	names []string
	apps  []*app
	i     int
	err   error
}

func (s *shooter) Update() error {
	if s.err != nil || s.i == len(s.apps) {
		if s.err != nil {
			return s.err
		}
		return ebiten.Termination
	}
	return nil
}

func (s *shooter) Draw(*ebiten.Image) {
	if s.i == len(s.apps) || s.err != nil {
		return
	}
	img := ebiten.NewImage(int(width*s.scale), int(height*s.scale))
	s.apps[s.i].layout(&canvas{dst: img, s: s.scale, alpha: 1})
	out := image.NewRGBA(img.Bounds())
	img.ReadPixels(out.Pix)
	img.Deallocate()
	f, err := os.Create(filepath.Join(s.dir, s.names[s.i]+".png"))
	if err == nil {
		err = png.Encode(f, out)
		f.Close()
	}
	s.err = err
	s.i++
}

func (s *shooter) Layout(int, int) (int, int) { return width / 2, height / 2 }
