// Package tray keeps RAP reachable while its window is closed: a notification-area icon, and a way
// for a second start of the app to reach the first.
package tray

import (
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32  = windows.NewLazySystemDLL("user32.dll")
	shell32 = windows.NewLazySystemDLL("shell32.dll")

	registerClass   = user32.NewProc("RegisterClassExW")
	createWindow    = user32.NewProc("CreateWindowExW")
	defWindowProc   = user32.NewProc("DefWindowProcW")
	destroyWindow   = user32.NewProc("DestroyWindow")
	postQuit        = user32.NewProc("PostQuitMessage")
	getMessage      = user32.NewProc("GetMessageW")
	dispatchMessage = user32.NewProc("DispatchMessageW")
	postMessage     = user32.NewProc("PostMessageW")
	findWindow      = user32.NewProc("FindWindowW")
	registerMessage = user32.NewProc("RegisterWindowMessageW")
	allowForeground = user32.NewProc("AllowSetForegroundWindow")
	setForeground   = user32.NewProc("SetForegroundWindow")
	loadIcon        = user32.NewProc("LoadIconW")
	createPopup     = user32.NewProc("CreatePopupMenu")
	appendMenu      = user32.NewProc("AppendMenuW")
	setDefaultItem  = user32.NewProc("SetMenuDefaultItem")
	trackPopup      = user32.NewProc("TrackPopupMenu")
	destroyMenu     = user32.NewProc("DestroyMenu")
	getCursorPos    = user32.NewProc("GetCursorPos")
	notifyIcon      = shell32.NewProc("Shell_NotifyIconW")
)

const (
	wmDestroy       = 0x0002
	wmClose         = 0x0010
	wmEndSession    = 0x0016
	wmLButtonUp     = 0x0202
	wmRButtonUp     = 0x0205
	wmTray          = 0x8001
	wmShow          = 0x8002
	nimAdd          = 0
	nimModify       = 1
	nimDelete       = 2
	nifMessage      = 1
	nifIcon         = 2
	nifTip          = 4
	nifInfo         = 16
	mfString        = 0
	mfChecked       = 8
	mfSeparator     = 0x800
	tpmReturnCmd    = 0x0100
	tpmRightAlign   = 0x0008
	idiApplication  = 32512
	asfwAny         = ^uintptr(0)
	windowClassName = "RAP-7f1f6a52"
)

// Item is one line of the menu; an empty Text draws a separator.
type Item struct {
	Text    string
	Checked bool
	Do      func()
}

type wndClass struct {
	size, style                        uint32
	proc                               uintptr
	clsExtra, wndExtra                 int32
	instance, icon, cursor, background uintptr
	menuName, className                *uint16
	iconSmall                          uintptr
}

type iconData struct {
	size           uint32
	wnd            uintptr
	id, flags, msg uint32
	icon           uintptr
	tip            [128]uint16
	state, mask    uint32
	info           [256]uint16
	version        uint32
	infoTitle      [64]uint16
	infoFlags      uint32
	guid           windows.GUID
	balloon        uintptr
}

type message struct {
	wnd            uintptr
	msg            uint32
	wparam, lparam uintptr
	time           uint32
	x, y           int32
	_              uint32
}

func str(s string) *uint16 { p, _ := windows.UTF16PtrFromString(s); return p }

// Run shows the icon until Windows, the user or Quit closes it; then it calls quit and returns. The
// first menu item is the default, also run by a click on the icon and by a second start of the app.
func Run(menu func() []Item, quit func()) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer quit()
	taskbar, _, _ := registerMessage.Call(uintptr(unsafe.Pointer(str("TaskbarCreated"))))
	inst := uintptr(0)
	windows.GetModuleHandleEx(0, nil, (*windows.Handle)(unsafe.Pointer(&inst)))
	icon, _, _ := loadIcon.Call(inst, 1)
	if icon == 0 {
		icon, _, _ = loadIcon.Call(0, idiApplication)
	}
	nid := iconData{id: 1, flags: nifMessage | nifIcon | nifTip, msg: wmTray, icon: icon}
	nid.size = uint32(unsafe.Sizeof(nid))
	copy(nid.tip[:], windows.StringToUTF16("RAP"))
	add := func() { notifyIcon.Call(nimAdd, uintptr(unsafe.Pointer(&nid))) }

	proc := windows.NewCallback(func(wnd, msg, w, l uintptr) uintptr {
		switch msg {
		case wmTray:
			switch l & 0xffff {
			case wmLButtonUp:
				menu()[0].Do()
			case wmRButtonUp:
				popup(wnd, menu())
			}
			return 0
		case wmShow:
			menu()[0].Do()
			return 0
		case wmClose:
			destroyWindow.Call(wnd)
			return 0
		case wmEndSession:
			if w != 0 { // Windows ends the process when this returns
				notifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
				quit()
			}
			return 0
		case wmDestroy:
			notifyIcon.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
			postQuit.Call(0)
			return 0
		case taskbar: // Explorer restarted
			add()
			return 0
		}
		r, _, _ := defWindowProc.Call(wnd, msg, w, l)
		return r
	})
	wc := wndClass{proc: proc, instance: inst, className: str(windowClassName)}
	wc.size = uint32(unsafe.Sizeof(wc))
	if r, _, err := registerClass.Call(uintptr(unsafe.Pointer(&wc))); r == 0 {
		return err
	}
	// A hidden top-level window: message-only ones never hear of TaskbarCreated or the end of the session.
	wnd, _, err := createWindow.Call(0, uintptr(unsafe.Pointer(wc.className)), uintptr(unsafe.Pointer(str("RAP"))), 0, 0, 0, 0, 0, 0, 0, inst, 0)
	if wnd == 0 {
		return err
	}
	nid.wnd = wnd
	add()
	var m message
	for {
		if r, _, _ := getMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0); int32(r) <= 0 {
			return nil
		}
		dispatchMessage.Call(uintptr(unsafe.Pointer(&m)))
	}
}

func popup(wnd uintptr, items []Item) {
	menu, _, _ := createPopup.Call()
	defer destroyMenu.Call(menu)
	for i, it := range items {
		flags := uintptr(mfString)
		if it.Text == "" {
			flags = mfSeparator
		}
		if it.Checked {
			flags |= mfChecked
		}
		appendMenu.Call(menu, flags, uintptr(i+1), uintptr(unsafe.Pointer(str(it.Text))))
	}
	setDefaultItem.Call(menu, 1, 0)
	var at struct{ x, y int32 }
	getCursorPos.Call(uintptr(unsafe.Pointer(&at)))
	setForeground.Call(wnd) // without it the menu stays open when the user clicks elsewhere
	n, _, _ := trackPopup.Call(menu, tpmReturnCmd|tpmRightAlign, uintptr(at.x), uintptr(at.y), 0, wnd, 0)
	if n > 0 && int(n) <= len(items) && items[n-1].Do != nil {
		items[n-1].Do()
	}
}

func running() uintptr {
	w, _, _ := findWindow.Call(uintptr(unsafe.Pointer(str(windowClassName))), 0)
	return w
}

// ShowRunning asks the running RAP to open its window.
func ShowRunning() {
	allowForeground.Call(asfwAny)
	postMessage.Call(running(), wmShow, 0, 0)
}

// Notify shows a Windows notification.
func Notify(text string) {
	n := iconData{wnd: running(), id: 1, flags: nifInfo, infoFlags: 1} // 1 = NIIF_INFO
	n.size = uint32(unsafe.Sizeof(n))
	copy(n.infoTitle[:], windows.StringToUTF16("RAP"))
	copy(n.info[:len(n.info)-1], windows.StringToUTF16(strings.ReplaceAll(text, "\x00", "")))
	notifyIcon.Call(nimModify, uintptr(unsafe.Pointer(&n)))
}

// Quit asks the running RAP to exit.
func Quit() {
	if w := running(); w != 0 {
		postMessage.Call(w, wmClose, 0, 0)
	}
}
