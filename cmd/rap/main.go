// RAP shares this PC's screen and views others, over the user's own Tailscale network.
package main

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
	"tailscale.com/feature/buildfeatures"

	"rap/internal/app"
	"rap/internal/clipboard"
	"rap/internal/host"
	"rap/internal/link"
	"rap/internal/tailnet"
	"rap/internal/tray"
	"rap/internal/ui"
	"rap/internal/viewer"
)

var version = "dev" // set by the release build

func main() {
	arg := ""
	if len(os.Args) > 1 {
		arg = os.Args[1]
	}
	switch arg {
	case "-viewer":
		log.SetPrefix("viewer: ")
		if err := viewer.Main(os.Stdin, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	case "-quit":
		tray.Quit()
		return
	}
	// The installer looks for this name too.
	if _, err := windows.CreateMutex(nil, false, windows.StringToUTF16Ptr("RAP-7f1f6a52")); errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
		if arg != "-hidden" {
			tray.ShowRunning()
		}
		return
	}
	if err := run(arg == "-hidden"); err != nil {
		log.Print(err)
		windows.MessageBox(0, windows.StringToUTF16Ptr("RAP could not start: "+err.Error()), windows.StringToUTF16Ptr("RAP"), windows.MB_ICONERROR)
		os.Exit(1)
	}
}

func run(hidden bool) error {
	base, err := os.UserCacheDir() // %LocalAppData%: the ID belongs to this PC and must not roam
	if err != nil {
		return err
	}
	dir := filepath.Join(base, "RAP")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if f, err := openLog(filepath.Join(dir, "rap.log")); err == nil {
		log.SetOutput(f)
		os.Stderr = f.file // the viewer process inherits it
		debug.SetCrashOutput(f.file, debug.CrashOptions{})
	}
	log.Printf("RAP %s", version)
	if buildfeatures.HasPeerAPIServer {
		log.Print("built without -tags ts_omit_peerapiserver: Tailscale opens a port on the local network")
	}
	// Tailscale's own settings, meant for other programs, could sign RAP in somewhere else.
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(strings.ToUpper(k), "TS_") {
			os.Unsetenv(k)
		}
	}

	set, err := app.Load(dir)
	if err != nil {
		return err
	}
	node, err := tailnet.Start(filepath.Join(dir, "tailscale"), set.ID(), openURL, log.Printf)
	if err != nil {
		return err
	}
	defer node.Close()
	a := app.New(set, app.Parts{
		Net:       node,
		NewSharer: func() app.Sharer { return sharer{host.New(log.Printf)} },
		Open: func(id string) (app.Window, error) {
			w, err := viewer.Open(id)
			if err != nil {
				return nil, err
			}
			return w, nil
		},
		Show: ui.Show, Hide: ui.Hide, Notify: tray.Notify, Logf: log.Printf,
	})
	defer a.Close()

	up := &updates{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go up.watch(ctx)

	quitting := make(chan struct{})
	quit := sync.OnceFunc(func() {
		close(quitting)
		a.Kick()
		a.Cancel()
		ui.Quit()
	})
	go func() {
		err := tray.Run(func() []tray.Item {
			sharing := a.State().Sharing
			items := []tray.Item{
				{Text: "Open RAP", Do: ui.Show},
				{Text: "Share this PC", Checked: sharing, Do: func() { a.SetSharing(!sharing) }},
			}
			if v := up.newer(); v != "" {
				items = append(items, tray.Item{Text: "Get RAP " + v, Do: func() { openURL(releases + "/latest") }})
			}
			return append(items, tray.Item{}, tray.Item{Text: "Quit", Do: quit})
		}, quit)
		if err != nil {
			log.Printf("no tray icon: %v", err)
		}
	}()

	if hidden {
		ui.Hide()
	}
	err = ui.Run(a.State, ui.Actions{
		NewPassword: a.NewPassword, SetSharing: a.SetSharing, Kick: a.Kick,
		Connect: a.Connect, Cancel: a.Cancel, SignIn: a.SignIn, SignOut: a.SignOut,
		Rename: a.Rename, Remove: a.Remove, Copy: func(s string) { go clipboard.New().Set(s) },
	})
	select {
	case <-quitting:
	default:
		quit()
	}
	time.AfterFunc(5*time.Second, func() { os.Exit(0) }) // never linger if something hangs while closing
	return err
}

// sharer narrows host.Host to what package app needs.
type sharer struct{ *host.Host }

func (s sharer) Run(c *link.Conn) error { return s.Host.Run(c) }

func openURL(u string) {
	if !strings.HasPrefix(u, "https://") {
		return
	}
	if err := windows.ShellExecute(0, windows.StringToUTF16Ptr("open"), windows.StringToUTF16Ptr(u), nil, nil, windows.SW_SHOWNORMAL); err != nil {
		log.Printf("browser: %v", err)
	}
}
