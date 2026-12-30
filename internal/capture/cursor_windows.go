//go:build windows

package capture

import (
	"errors"
	"image"
	"unsafe"

	"github.com/kbinani/screenshot"
	"golang.org/x/sys/windows"

	"rap/internal/protocol"
)

var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	gdi32            = windows.NewLazySystemDLL("gdi32.dll")
	getCursorInfo    = user32.NewProc("GetCursorInfo")
	getIconInfo      = user32.NewProc("GetIconInfo")
	drawIconEx       = user32.NewProc("DrawIconEx")
	getObject        = gdi32.NewProc("GetObjectW")
	createCompatDC   = gdi32.NewProc("CreateCompatibleDC")
	createDIBSection = gdi32.NewProc("CreateDIBSection")
	selectObject     = gdi32.NewProc("SelectObject")
	deleteObject     = gdi32.NewProc("DeleteObject")
	deleteDC         = gdi32.NewProc("DeleteDC")
	gdiFlush         = gdi32.NewProc("GdiFlush")
	errCursor        = errors.New("capture: cannot read the cursor")
)

type iconInfo struct {
	icon       int32
	hotX, hotY uint32
	mask, col  uintptr
}

type bitmap struct {
	typ, w, h, widthBytes int32
	planes, bpp           uint16
	bits                  uintptr
}

// Pointer reads the pointer. It is never part of what Grab returns: Windows draws it as an overlay.
func Pointer() (PointerState, error) {
	var ci struct {
		size, flags uint32
		cursor      uintptr
		x, y        int32
	}
	ci.size = uint32(unsafe.Sizeof(ci))
	if r, _, _ := getCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 {
		return PointerState{}, errCursor
	}
	b := screenshot.GetDisplayBounds(primary())
	p := image.Pt(int(ci.x), int(ci.y))
	return PointerState{Shape: ci.cursor, X: p.X - b.Min.X, Y: p.Y - b.Min.Y,
		Visible: ci.flags == 1 && ci.cursor != 0 && p.In(b)}, nil // 1 = CURSOR_SHOWING
}

// CursorShape draws the cursor handle from a PointerState. An animated cursor gives its first frame.
func CursorShape(cursor uintptr) (protocol.Cursor, error) {
	var ii iconInfo
	if r, _, _ := getIconInfo.Call(cursor, uintptr(unsafe.Pointer(&ii))); r == 0 {
		return protocol.Cursor{}, errCursor
	}
	defer deleteObject.Call(ii.mask)
	if ii.col != 0 {
		defer deleteObject.Call(ii.col)
	}
	var bm bitmap
	src := ii.col
	if src == 0 {
		src = ii.mask
	}
	getObject.Call(src, unsafe.Sizeof(bm), uintptr(unsafe.Pointer(&bm)))
	w, h := int(bm.w), int(bm.h)
	if ii.col == 0 {
		h /= 2 // monochrome: the mask holds the AND and XOR halves
	}
	if w <= 0 || h <= 0 || w > 512 || h > 512 {
		return protocol.Cursor{}, errCursor
	}

	dc, _, _ := createCompatDC.Call(0)
	if dc == 0 {
		return protocol.Cursor{}, errCursor
	}
	defer deleteDC.Call(dc)
	header := struct {
		size             uint32
		w, h             int32
		planes, bpp      uint16
		compression      uint32
		image            uint32
		ppmX, ppmY       int32
		used, importance uint32
	}{size: 40, w: int32(w), h: int32(-h), planes: 1, bpp: 32} // negative height: top row first
	var bits *byte
	dib, _, _ := createDIBSection.Call(dc, uintptr(unsafe.Pointer(&header)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if dib == 0 {
		return protocol.Cursor{}, errCursor
	}
	defer deleteObject.Call(dib)
	old, _, _ := selectObject.Call(dc, dib)
	defer selectObject.Call(dc, old)
	px := unsafe.Slice(bits, 4*w*h)
	render := func(bg byte) []byte {
		for i := range px {
			px[i] = bg
		}
		drawIconEx.Call(dc, 0, 0, cursor, uintptr(w), uintptr(h), 0, 0, 3) // DI_NORMAL
		gdiFlush.Call()
		return append([]byte(nil), px...)
	}
	black := render(0)
	return shape(black, render(255), w, h, int(ii.hotX), int(ii.hotY)), nil
}
