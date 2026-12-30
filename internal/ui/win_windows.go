package ui

import (
	"sync/atomic"
	"unicode/utf16"
	"unsafe"

	"github.com/hajimehoshi/ebiten/v2"
	"golang.org/x/sys/windows"
)

var (
	user32   = windows.NewLazySystemDLL("user32.dll")
	kernel32 = windows.NewLazySystemDLL("kernel32.dll")
	dwmapi   = windows.NewLazySystemDLL("dwmapi.dll")

	procShowWindowAsync      = user32.NewProc("ShowWindowAsync")
	procSetForegroundWindow  = user32.NewProc("SetForegroundWindow")
	procIsIconic             = user32.NewProc("IsIconic")
	procSystemParametersInfo = user32.NewProc("SystemParametersInfoW")
	procOpenClipboard        = user32.NewProc("OpenClipboard")
	procCloseClipboard       = user32.NewProc("CloseClipboard")
	procGetClipboardData     = user32.NewProc("GetClipboardData")
	procGlobalLock           = kernel32.NewProc("GlobalLock")
	procGlobalUnlock         = kernel32.NewProc("GlobalUnlock")
	procGlobalSize           = kernel32.NewProc("GlobalSize")
	procMoveMemory           = kernel32.NewProc("RtlMoveMemory")
	procDwmSetAttribute      = dwmapi.NewProc("DwmSetWindowAttribute")

	hwnd atomic.Uintptr
)

// initWindow finds this process's window and darkens its title bar.
func initWindow() {
	ebiten.RunOnMainThread(func() {
		pid := windows.GetCurrentProcessId()
		cb := windows.NewCallback(func(h windows.HWND, _ uintptr) uintptr {
			var owner uint32
			windows.GetWindowThreadProcessId(h, &owner)
			var class [32]uint16
			n, _ := windows.GetClassName(h, &class[0], int32(len(class)))
			// The process may own other windows (tray, IME); GLFW30 is Ebiten's.
			if owner == pid && windows.UTF16ToString(class[:n]) == "GLFW30" {
				hwnd.Store(uintptr(h))
				return 0
			}
			return 1
		})
		_ = windows.EnumWindows(cb, nil) // errors when the callback stops early
		h := hwnd.Load()
		if h == 0 {
			return
		}
		dark, caption := int32(1), uint32(0x21_1d_1b)                         // COLORREF is BGR
		procDwmSetAttribute.Call(h, 20, uintptr(unsafe.Pointer(&dark)), 4)    // DWMWA_USE_IMMERSIVE_DARK_MODE
		procDwmSetAttribute.Call(h, 35, uintptr(unsafe.Pointer(&caption)), 4) // DWMWA_CAPTION_COLOR, Windows 11
	})
}

func showWindow(show bool) {
	h := hwnd.Load()
	if h == 0 {
		return // initWindow applies the latest wish
	}
	// Async so that a call from the game loop cannot deadlock against the window thread.
	if !show {
		procShowWindowAsync.Call(h, windows.SW_HIDE)
		return
	}
	cmd := uintptr(windows.SW_SHOW)
	if iconic, _, _ := procIsIconic.Call(h); iconic != 0 {
		cmd = windows.SW_RESTORE
	}
	procShowWindowAsync.Call(h, cmd)
	procSetForegroundWindow.Call(h)
}

func animationsEnabled() bool {
	on := int32(1)
	procSystemParametersInfo.Call(0x1042, 0, uintptr(unsafe.Pointer(&on)), 0) // SPI_GETCLIENTAREAANIMATION
	return on != 0
}

func readClipboard() string {
	if ok, _, _ := procOpenClipboard.Call(0); ok == 0 {
		return ""
	}
	defer procCloseClipboard.Call()
	h, _, _ := procGetClipboardData.Call(13) // CF_UNICODETEXT
	if h == 0 {
		return ""
	}
	p, _, _ := procGlobalLock.Call(h)
	if p == 0 {
		return ""
	}
	defer procGlobalUnlock.Call(h)
	size, _, _ := procGlobalSize.Call(h)
	// Nothing typed here is long, so a huge clipboard is only read in part.
	buf := make([]uint16, min(size/2, 256))
	if len(buf) == 0 {
		return ""
	}
	procMoveMemory.Call(uintptr(unsafe.Pointer(&buf[0])), p, uintptr(len(buf)*2))
	for i, c := range buf {
		if c == 0 {
			buf = buf[:i]
			break
		}
	}
	return string(utf16.Decode(buf))
}
