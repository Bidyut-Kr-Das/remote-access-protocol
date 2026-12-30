// Package link connects a viewer to a host: password proof over a stream, then WebRTC over
// datagrams for video, input and clipboard. It knows nothing about Tailscale or screens.
package link

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"sync"
	"syscall"
	"time"

	"filippo.io/cpace"
)

var (
	ErrWrongPassword = errors.New("link: wrong password")
	ErrBusy          = errors.New("link: host is busy")
	ErrLocked        = errors.New("link: too many wrong passwords")
	ErrVersion       = errors.New("link: the two PCs run different versions")
	ErrRefused       = errors.New("link: the host hung up") // sharing is off
	errProtocol      = errors.New("link: unexpected handshake message")
)

// hello opens every connection; bump the digit when the wire format changes.
const hello = "RAP3\x01"

const (
	stOK byte = iota
	stWrong
	stBusy
	stLocked
	stVersion
)

var statusErr = map[byte]error{stWrong: ErrWrongPassword, stBusy: ErrBusy, stLocked: ErrLocked, stVersion: ErrVersion}

// Until the password is proven a peer can make us read this much, no more.
const maxSignal = 16 << 10

func writeBlob(w io.Writer, b []byte) error {
	if len(b) > maxSignal {
		return errProtocol
	}
	_, err := w.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(b))), b...))
	return err
}

func readBlob(r io.Reader, max int) ([]byte, error) {
	var h [2]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint16(h[:]))
	if n == 0 || n > max {
		return nil, errProtocol
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return b, err
}

// The exchange (CPace, a PAKE) gives both ends the same key only if they hold the same password.
// A wrong guess costs one online attempt and nothing seen on the wire helps guess offline. The key
// then authenticates both session descriptions, which carry the DTLS certificate fingerprints, so
// nobody between the two ends can swap in their own keys.
func info(hostID string) *cpace.ContextInfo {
	return cpace.NewContextInfo("viewer", hostID, []byte(hello))
}

func mac(key []byte, role string, parts ...[]byte) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(role))
	for _, p := range parts {
		binary.Write(h, binary.BigEndian, uint32(len(p)))
		h.Write(p)
	}
	return h.Sum(nil)
}

func sealed(key []byte, role string, body []byte, bound ...[]byte) []byte {
	return append(mac(key, role, append(bound, body)...), body...)
}

func open(key []byte, role string, msg []byte, bound ...[]byte) ([]byte, bool) {
	if len(msg) < sha256.Size {
		return nil, false
	}
	body := msg[sha256.Size:]
	return body, hmac.Equal(msg[:sha256.Size], mac(key, role, append(bound, body)...))
}

// authViewer proves password to the host, sends offer and returns the host's answer.
func authViewer(c io.ReadWriter, hostID, password string, offer []byte) ([]byte, error) {
	msgA, st, err := cpace.Start(password, info(hostID))
	if err != nil {
		return nil, err
	}
	if _, err := c.Write([]byte(hello)); err != nil {
		return nil, err
	}
	if err := writeBlob(c, msgA); err != nil {
		return nil, err
	}
	msgB, err := readStatus(c, 33)
	if errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET) {
		return nil, ErrRefused
	}
	if err != nil {
		return nil, err
	}
	key, err := st.Finish(msgB)
	if err != nil {
		return nil, err
	}
	if err := writeBlob(c, sealed(key, "viewer", offer)); err != nil {
		return nil, err
	}
	msg, err := readStatus(c, maxSignal)
	if err != nil {
		return nil, err
	}
	answer, ok := open(key, "host", msg, offer)
	if !ok {
		return nil, ErrWrongPassword // the other end does not know the password either
	}
	return answer, nil
}

func readStatus(r io.Reader, max int) ([]byte, error) {
	b, err := readBlob(r, max)
	if err != nil {
		return nil, err
	}
	if b[0] != stOK {
		if err := statusErr[b[0]]; err != nil {
			return nil, err
		}
		return nil, errProtocol
	}
	return b[1:], nil
}

// authHost checks the viewer's password. decide runs only once it is proven: it turns the offer
// into an answer, or returns ErrBusy.
func authHost(c io.ReadWriter, hostID, password, peer string, lim *Limiter, decide func(offer []byte) ([]byte, error)) error {
	refuse := func(st byte) error {
		writeBlob(c, []byte{st})
		return statusErr[st]
	}
	h := make([]byte, len(hello))
	if _, err := io.ReadFull(c, h); err != nil {
		return err
	}
	if string(h) != hello {
		if string(h[:3]) == hello[:3] {
			return refuse(stVersion)
		}
		return errProtocol
	}
	// Counted up front, so parallel connections cannot all guess before the first one fails. Our reply
	// tells nothing about the password: only a wrong proof is a guess, a dropped connection is not.
	if !lim.Try(peer) {
		return refuse(stLocked)
	}
	guessed := false
	defer func() {
		if !guessed {
			lim.Undo(peer)
		}
	}()
	msgA, err := readBlob(c, 48)
	if err != nil {
		return err
	}
	msgB, key, err := cpace.Exchange(password, info(hostID), msgA)
	if err != nil {
		return err
	}
	if err := writeBlob(c, append([]byte{stOK}, msgB...)); err != nil {
		return err
	}
	msg, err := readBlob(c, maxSignal)
	if err != nil {
		return err
	}
	offer, ok := open(key, "viewer", msg)
	if !ok {
		guessed = true
		return refuse(stWrong)
	}
	answer, err := decide(offer)
	if errors.Is(err, ErrBusy) {
		return refuse(stBusy)
	}
	if err != nil {
		return err
	}
	return writeBlob(c, append([]byte{stOK}, sealed(key, "host", answer, offer)...))
}

// Limiter slows password guessing: maxTries wrong passwords lock a peer out for lockout, and
// maxTotal from everyone together lock everyone out, so many devices cannot share the guessing.
type Limiter struct {
	mu    sync.Mutex
	now   func() time.Time
	peers map[string]*tries
	total tries
}

type tries struct {
	n     int
	since time.Time
}

const (
	maxTries = 5
	maxTotal = 30
	lockout  = time.Minute
)

func NewLimiter() *Limiter { return &Limiter{now: time.Now, peers: map[string]*tries{}} }

func (t *tries) full(now time.Time, max int) bool {
	if now.Sub(t.since) > lockout {
		*t = tries{}
	}
	return t.n >= max
}

// Try records an attempt by peer and reports whether it may go ahead.
func (l *Limiter) Try(peer string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for k, t := range l.peers { // stays small: at most maxTotal new entries a minute
		if now.Sub(t.since) > lockout {
			delete(l.peers, k)
		}
	}
	p := l.peers[peer]
	if p == nil {
		p = &tries{}
	}
	if p.full(now, maxTries) || l.total.full(now, maxTotal) {
		return false
	}
	l.peers[peer] = p
	for _, t := range []*tries{p, &l.total} {
		t.n++
		t.since = now
	}
	return true
}

// Undo takes back one attempt that was not a wrong password.
func (l *Limiter) Undo(peer string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if p := l.peers[peer]; p != nil && p.n > 0 {
		p.n--
		l.total.n = max(l.total.n-1, 0)
	}
}
