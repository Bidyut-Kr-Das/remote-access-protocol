package viewer

import (
	"image"
	"log"
	"runtime"
	"sync/atomic"
	"unsafe"

	"github.com/hajimehoshi/ebiten/v2"
	"golang.org/x/image/draw"
	"golang.org/x/sys/windows"

	"rap/internal/protocol"
)

var (
	user32 = windows.NewLazySystemDLL("user32.dll")
	gdi32  = windows.NewLazySystemDLL("gdi32.dll")
	dwmapi = windows.NewLazySystemDLL("dwmapi.dll")

	pSetWindowLongPtr = user32.NewProc("SetWindowLongPtrW")
	pCallWindowProc   = user32.NewProc("CallWindowProcW")
	pPostMessage      = user32.NewProc("PostMessageW")
	pPostThread       = user32.NewProc("PostThreadMessageW")
	pGetMessage       = user32.NewProc("GetMessageW")
	pPeekMessage      = user32.NewProc("PeekMessageW")
	pSetHook          = user32.NewProc("SetWindowsHookExW")
	pUnhook           = user32.NewProc("UnhookWindowsHookEx")
	pNextHook         = user32.NewProc("CallNextHookEx")
	pForeground       = user32.NewProc("GetForegroundWindow")
	pKeyState         = user32.NewProc("GetAsyncKeyState")
	pIsIconic         = user32.NewProc("IsIconic")
	pSetCapture       = user32.NewProc("SetCapture")
	pReleaseCapture   = user32.NewProc("ReleaseCapture")
	pTrackMouse       = user32.NewProc("TrackMouseEvent")
	pScreenToClient   = user32.NewProc("ScreenToClient")
	pSetCursor        = user32.NewProc("SetCursor")
	pCreateIcon       = user32.NewProc("CreateIconIndirect")
	pDestroyIcon      = user32.NewProc("DestroyIcon")
	pGetDC            = user32.NewProc("GetDC")
	pReleaseDC        = user32.NewProc("ReleaseDC")
	pMonitorFromWin   = user32.NewProc("MonitorFromWindow")
	pMonitorInfo      = user32.NewProc("GetMonitorInfoW")
	pWindowRect       = user32.NewProc("GetWindowRect")
	pClientRect       = user32.NewProc("GetClientRect")
	pSetWindowPos     = user32.NewProc("SetWindowPos")
	pSysParams        = user32.NewProc("SystemParametersInfoW")
	pCreateDIB        = gdi32.NewProc("CreateDIBSection")
	pCreateBitmap     = gdi32.NewProc("CreateBitmap")
	pDeleteObject     = gdi32.NewProc("DeleteObject")
	pDwmSet           = dwmapi.NewProc("DwmSetWindowAttribute")
)

const (
	wmSize, wmSetFocus, wmKillFocus, wmSetCursor = 0x0005, 0x0007, 0x0008, 0x0020
	wmMouseMove, wmLDown, wmLUp, wmLDouble       = 0x0200, 0x0201, 0x0202, 0x0203
	wmRDown, wmRUp, wmRDouble                    = 0x0204, 0x0205, 0x0206
	wmMDown, wmMUp, wmMDouble                    = 0x0207, 0x0208, 0x0209
	wmWheel, wmXDown, wmXUp, wmXDouble, wmHWheel = 0x020A, 0x020B, 0x020C, 0x020D, 0x020E
	wmCaptureChanged, wmMouseLeave               = 0x0215, 0x02A3
	wmQuit, wmKeyDown                            = 0x0012, 0x0100
	wmCursor                                     = 0x8000 + 1 // WM_APP: the pointer's look changed
	wmHook                                       = 0x8000 + 2 // to the hook thread: wParam 1 on, 0 off
)

var (
	hwnd     atomic.Uintptr
	hookTID  atomic.Uint32
	hookDone chan struct{}

	// Window thread only.
	oldProc  uintptr
	current  *child
	tracking bool
	held     [6]bool
	icon     uintptr
	iconKey  struct {
		c *protocol.Cursor
		k float64
	}

	noHook bool // the window test must not take the keyboard from whoever is using the PC
)

var inFront = func() bool {
	h := hwnd.Load()
	fg, _, _ := pForeground.Call()
	iconic, _, _ := pIsIconic.Call(h)
	return h != 0 && fg == h && iconic == 0
}

func animationsEnabled() bool {
	on := int32(1)
	pSysParams.Call(0x1042, 0, uintptr(unsafe.Pointer(&on)), 0) // SPI_GETCLIENTAREAANIMATION
	return on != 0
}

// setupWindow darkens the title bar, takes over the window's mouse and focus messages and starts the
// keyboard hook thread. Ebiten's own input is not used: it has no system keys and only polls.
func setupWindow(c *child) {
	ebiten.RunOnMainThread(func() {
		pid := windows.GetCurrentProcessId()
		windows.EnumWindows(windows.NewCallback(func(h windows.HWND, _ uintptr) uintptr {
			var owner uint32
			windows.GetWindowThreadProcessId(h, &owner)
			var class [32]uint16
			n, _ := windows.GetClassName(h, &class[0], int32(len(class)))
			// The process may own other windows (IME); GLFW30 is Ebiten's.
			if owner == pid && windows.UTF16ToString(class[:n]) == "GLFW30" {
				hwnd.Store(uintptr(h))
				return 0
			}
			return 1
		}), nil)
		h := hwnd.Load()
		if h == 0 {
			return
		}
		dark := int32(1)
		pDwmSet.Call(h, 20, uintptr(unsafe.Pointer(&dark)), 4) // DWMWA_USE_IMMERSIVE_DARK_MODE
		current = c
		hookDone = make(chan struct{})
		started := make(chan struct{})
		go hookThread(c, started)
		<-started
		oldProc, _, _ = pSetWindowLongPtr.Call(h, ^uintptr(3), windows.NewCallback(wndProc)) // GWLP_WNDPROC
		if f, _, _ := pForeground.Call(); f == h {
			c.focus(true)
		}
	})
}

func closeWindow() {
	if tid := hookTID.Load(); tid != 0 {
		pPostThread.Call(uintptr(tid), wmQuit, 0, 0)
		<-hookDone
	}
}

func hook(on bool) {
	var w uintptr
	if on && !noHook {
		w = 1
	}
	pPostThread.Call(uintptr(hookTID.Load()), wmHook, w, 0)
}

type msg struct {
	hwnd           uintptr
	message        uint32
	wParam, lParam uintptr
	time           uint32
	x, y           int32
	_              uint32
}

type keyEvent struct {
	vk, scan, flags, time uint32
	extra                 uintptr
}

// hookThread owns the low-level keyboard hook. It has its own message loop because Windows drops, and
// meanwhile delays every key for, a hook whose thread is busy.
func hookThread(c *child, started chan struct{}) {
	runtime.LockOSThread()
	defer close(hookDone)
	var m msg
	pPeekMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 0) // makes the queue that posts go to
	hookTID.Store(windows.GetCurrentThreadId())
	close(started)

	var f keyFilter
	// lParam is Windows' memory, so it is declared as the pointer it is.
	proc := windows.NewCallback(func(code int32, w uintptr, k *keyEvent) uintptr {
		if code == 0 {
			down, _, _ := pKeyState.Call(uintptr(k.vk))
			up := k.flags&0x80 != 0 // LLKHF_UP
			switch f.filter(k.vk, k.scan, up, inFront(), down&0x8000 != 0) {
			case keyForward:
				c.in.Key(uint16(k.vk), !up)
				return 1
			case keyFullscreen:
				c.toggleFullscreen()
				return 1
			case keySwallow:
				return 1
			case keySecure:
				c.in.Lift()
			}
		}
		r, _, _ := pNextHook.Call(0, uintptr(code), w, uintptr(unsafe.Pointer(k)))
		return r
	})
	var installed uintptr
	for {
		r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
		if int32(r) <= 0 {
			break
		}
		if m.message != wmHook {
			continue
		}
		// Installed afresh each time: Windows silently removes a hook that was once too slow.
		if installed != 0 {
			pUnhook.Call(installed)
			installed = 0
		}
		if m.wParam != 0 {
			var self windows.Handle
			windows.GetModuleHandleEx(0, nil, &self)
			var err error
			if installed, _, err = pSetHook.Call(13, proc, uintptr(self), 0); installed == 0 { // WH_KEYBOARD_LL
				log.Printf("viewer: keyboard hook: %v", err)
			}
		}
	}
	if installed != 0 {
		pUnhook.Call(installed)
	}
}

// refreshCursor asks the window thread to look at the pointer again. Safe from any goroutine.
func refreshCursor() {
	if h := hwnd.Load(); h != 0 {
		pPostMessage.Call(h, wmCursor, 0, 0)
	}
}

func point(l uintptr) (int, int) { return int(int16(l)), int(int16(l >> 16)) }

func wndProc(h, m, w, l uintptr) uintptr {
	c := current
	x, y := point(l)
	button := func(n byte, down bool) {
		held[n] = down
		if down {
			pSetCapture.Call(h) // a drag that leaves the window still ends
		}
		c.button(n, down, x, y)
		if !down && held == [6]bool{} {
			pReleaseCapture.Call()
		}
	}
	switch m {
	case wmSetFocus:
		c.focus(true)
	case wmKillFocus:
		c.focus(false)
	case wmKeyDown:
		// Only reaches here while the hook is off, as it is when reconnecting.
		if w == vkF11 && l&(1<<30) == 0 { // not a repeat
			c.toggleFullscreen()
		}
	case wmSize:
		c.minimise(w == 1) // SIZE_MINIMIZED
	case wmMouseMove:
		if !tracking {
			t := struct {
				size, flags uint32
				track       uintptr
				hover       uint32
			}{24, 2, h, 0} // TME_LEAVE
			pTrackMouse.Call(uintptr(unsafe.Pointer(&t)))
			tracking = true
		}
		c.mouseMove(x, y)
		applyCursor(c) // WM_SETCURSOR came first, with the old position
	case wmMouseLeave:
		tracking = false
		c.mouseLeave()
	case wmLDown, wmLDouble:
		button(1, true)
	case wmLUp:
		button(1, false)
	case wmRDown, wmRDouble:
		button(2, true)
	case wmRUp:
		button(2, false)
	case wmMDown, wmMDouble:
		button(3, true)
	case wmMUp:
		button(3, false)
	case wmXDown, wmXDouble, wmXUp:
		if n := w >> 16; n == 1 || n == 2 {
			button(byte(3+n), m != wmXUp)
		}
	case wmCaptureChanged:
		// Another window took the mouse in mid drag: the button-up will never come.
		if l != h && held != [6]bool{} {
			for n, down := range held {
				if down {
					held[n] = false
					c.button(byte(n), false, c.mouseX, c.mouseY)
				}
			}
		}
	case wmWheel, wmHWheel:
		p := struct{ x, y int32 }{int32(x), int32(y)} // these two carry screen coordinates
		pScreenToClient.Call(h, uintptr(unsafe.Pointer(&p)))
		if d := int16(w >> 16); m == wmWheel {
			c.wheel(0, d, int(p.x), int(p.y))
		} else {
			c.wheel(d, 0, int(p.x), int(p.y))
		}
	case wmSetCursor:
		if l&0xffff == 1 && applyCursor(c) { // HTCLIENT
			return 1
		}
	case wmCursor:
		if tracking {
			applyCursor(c)
		}
		return 0
	}
	r, _, _ := pCallWindowProc.Call(oldProc, h, m, w, l)
	return r
}

// applyCursor makes the system pointer the host's, so it moves with no delay and costs no redraw.
// It reports false where the usual pointer belongs.
func applyCursor(c *child) bool {
	cur, k, hide, usual := c.pointer()
	switch {
	case usual:
		// GLFW sets its own only on WM_SETCURSOR, so a change without a move needs it here too.
		arrow, _ := loadArrow()
		pSetCursor.Call(arrow)
		return false
	case hide:
		pSetCursor.Call(0)
		return true
	}
	if key := (struct {
		c *protocol.Cursor
		k float64
	}{cur, k}); key != iconKey {
		n := makeCursor(cur, k)
		if n == 0 {
			return false
		}
		pSetCursor.Call(n)
		if icon != 0 {
			pDestroyIcon.Call(icon)
		}
		icon, iconKey = n, key
	}
	pSetCursor.Call(icon)
	return true
}

var pLoadCursor = user32.NewProc("LoadCursorW")

func loadArrow() (uintptr, error) {
	r, _, err := pLoadCursor.Call(0, 32512) // IDC_ARROW
	return r, err
}

// makeCursor builds a Windows cursor from the host's picture at k times its size.
func makeCursor(c *protocol.Cursor, k float64) uintptr {
	src := &image.RGBA{Pix: c.Pix, Stride: 4 * int(c.W), Rect: image.Rect(0, 0, int(c.W), int(c.H))}
	w, h := min(max(int(float64(c.W)*k+.5), 1), 256), min(max(int(float64(c.H)*k+.5), 1), 256)
	scaled := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(scaled, scaled.Rect, src, src.Rect, draw.Src, nil)

	header := struct {
		size                   uint32
		width, height          int32
		planes, bits           uint16
		compression, imageSize uint32
		ppmX, ppmY             int32
		used, important        uint32
	}{size: 40, width: int32(w), height: -int32(h), planes: 1, bits: 32}
	var bits *byte
	dc, _, _ := pGetDC.Call(0)
	colour, _, _ := pCreateDIB.Call(dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	pReleaseDC.Call(0, dc)
	if colour == 0 || bits == nil {
		return 0
	}
	defer pDeleteObject.Call(colour)
	// Windows wants BGRA with plain, not premultiplied, alpha.
	out := unsafe.Slice(bits, 4*w*h)
	for i := 0; i < len(out); i += 4 {
		r, g, b, a := int(scaled.Pix[i]), int(scaled.Pix[i+1]), int(scaled.Pix[i+2]), int(scaled.Pix[i+3])
		if a > 0 {
			out[i], out[i+1], out[i+2], out[i+3] = byte(min(b*255/a, 255)), byte(min(g*255/a, 255)), byte(min(r*255/a, 255)), byte(a)
		}
	}
	zero := make([]byte, (w+15)/16*2*h)
	mask, _, _ := pCreateBitmap.Call(uintptr(w), uintptr(h), 1, 1, uintptr(unsafe.Pointer(&zero[0])))
	if mask == 0 {
		return 0
	}
	defer pDeleteObject.Call(mask)
	info := struct {
		icon         int32
		hotX, hotY   uint32
		mask, colour uintptr
	}{0, uint32(min(int(float64(c.HotX)*k+.5), w-1)), uint32(min(int(float64(c.HotY)*k+.5), h-1)), mask, colour}
	r, _, _ := pCreateIcon.Call(uintptr(unsafe.Pointer(&info)))
	return r
}

type winRect struct{ l, t, r, b int32 }

// fitWindow sizes the window to show a sw x sh picture 1:1, or as large as the work area allows.
func fitWindow(sw, sh int) {
	h := hwnd.Load()
	if h == 0 {
		return
	}
	ebiten.RunOnMainThread(func() {
		mon, _, _ := pMonitorFromWin.Call(h, 2) // nearest
		info := struct {
			size          uint32
			monitor, work winRect
			flags         uint32
		}{size: 40}
		var win, client winRect
		if r, _, _ := pMonitorInfo.Call(mon, uintptr(unsafe.Pointer(&info))); r == 0 {
			return
		}
		pWindowRect.Call(h, uintptr(unsafe.Pointer(&win)))
		pClientRect.Call(h, uintptr(unsafe.Pointer(&client)))
		bw, bh := int(win.r-win.l-client.r), int(win.b-win.t-client.b)
		ww, wh := int(info.work.r-info.work.l), int(info.work.b-info.work.t)
		cw, ch := sw, sh
		if cw > ww-bw || ch > wh-bh {
			s := min(float64(ww-bw)/float64(sw), float64(wh-bh)/float64(sh))
			cw, ch = int(float64(sw)*s), int(float64(sh)*s)
		}
		if cw <= 0 || ch <= 0 {
			return
		}
		x, y := int(info.work.l)+(ww-cw-bw)/2, int(info.work.t)+(wh-ch-bh)/2
		pSetWindowPos.Call(h, 0, uintptr(x), uintptr(y), uintptr(cw+bw), uintptr(ch+bh), 0x14) // NOZORDER | NOACTIVATE
	})
}
