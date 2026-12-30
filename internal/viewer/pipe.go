package viewer

import (
	"encoding/binary"
	"errors"
	"io"

	"rap/internal/protocol"
)

// The pipe carries frames of [kind][u32 length][payload].
const (
	kindID        byte = 'I' // down
	kindAU        byte = 'F' // down
	kindConnected byte = 'C' // down
	kindDelay     byte = 'D' // down
	kindMsg       byte = 'M' // both ways
	kindKeyFrame  byte = 'K' // up

	maxID = 16
	maxAU = 8 << 20 // the link's own frame limit
)

var errPipe = errors.New("viewer: bad data on the pipe")

// Each direction has its own limits: the parent must not let the child make it allocate much.
func downLimit(kind byte) int {
	switch kind {
	case kindID:
		return maxID
	case kindAU:
		return maxAU
	case kindConnected:
		return 1
	case kindDelay:
		return 8
	case kindMsg:
		return protocol.MaxMessage
	}
	return -1
}

func upLimit(kind byte) int {
	switch kind {
	case kindMsg:
		return protocol.MaxMessage
	case kindKeyFrame:
		return 0
	}
	return -1
}

func writeFrame(w io.Writer, kind byte, p []byte) error {
	h := [5]byte{kind}
	binary.BigEndian.PutUint32(h[1:], uint32(len(p)))
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	_, err := w.Write(p)
	return err
}

func readFrame(r io.Reader, limit func(byte) int) (byte, []byte, error) {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[1:])
	if max := limit(h[0]); max < 0 || uint64(n) > uint64(max) {
		return 0, nil, errPipe
	}
	p := make([]byte, n)
	if _, err := io.ReadFull(r, p); err != nil {
		return 0, nil, io.ErrUnexpectedEOF
	}
	return h[0], p, nil
}
