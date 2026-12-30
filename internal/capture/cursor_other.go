//go:build !windows

package capture

import (
	"errors"

	"rap/internal/protocol"
)

var errCursor = errors.New("capture: the cursor is Windows-only")

func Pointer() (PointerState, error)               { return PointerState{}, errCursor }
func CursorShape(uintptr) (protocol.Cursor, error) { return protocol.Cursor{}, errCursor }
