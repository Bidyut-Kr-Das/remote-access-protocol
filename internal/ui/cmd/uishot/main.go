//go:build uishot

// Command uishot is a development tool for the control panel:
//
//	go run -tags uishot ./internal/ui/cmd/uishot -shots DIR [-scale 1.5]
//	go run -tags uishot ./internal/ui/cmd/uishot -for 30s [-hide]
package main

import (
	"flag"
	"log"
	"time"

	"rap/internal/ui"
)

func main() {
	shots := flag.String("shots", "", "directory to save screenshots in")
	scale := flag.Float64("scale", 1, "screenshot scale factor")
	runFor := flag.Duration("for", 15*time.Second, "how long to run the window with fake state")
	hide := flag.Bool("hide", false, "hide the window after 3 seconds, show it again 3 seconds before the end")
	flag.Parse()
	if *shots != "" {
		if err := ui.Shoot(*shots, *scale); err != nil {
			log.Fatal(err)
		}
		return
	}
	st := ui.State{ID: "482915307", Password: "m7kq-2xvd", Sharing: true, TS: ui.TSConnected, Account: "you@example.com"}
	if *hide {
		time.AfterFunc(3*time.Second, ui.Hide)
		time.AfterFunc(*runFor-3*time.Second, ui.Show)
	}
	time.AfterFunc(*runFor, ui.Quit)
	nop := func() {}
	err := ui.Run(func() ui.State { return st }, ui.Actions{
		NewPassword: nop, Kick: nop, Cancel: nop, SignIn: nop, SignOut: nop,
		SetSharing: func(on bool) { st.Sharing = on },
		Connect:    func(string, string) {},
		Rename:     func(string, string) {},
		Remove:     func(string) {},
		Copy:       func(string) {},
	})
	if err != nil {
		log.Fatal(err)
	}
}
