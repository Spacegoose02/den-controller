package connections

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync/atomic"
)

var errGuest = errors.New("guest session")

// noGuest refuses a server that signs the user in as a guest. The SMB library
// checks that only in the server's first answer, and servers say it in the
// last one. A guest session has no signatures, so accepting it would let
// anyone on the network pretend to be the server.
//
// It reads whole messages while signing in, and is a plain connection after.
type noGuest struct {
	net.Conn
	done  atomic.Bool
	guest atomic.Bool
	rest  []byte
}

func (c *noGuest) Read(p []byte) (int, error) {
	if len(c.rest) == 0 {
		if c.done.Load() {
			return c.Conn.Read(p)
		}
		// Each message has a 4-byte header with its length in the last three.
		b := make([]byte, 4)
		if _, err := io.ReadFull(c.Conn, b); err != nil {
			return 0, err
		}
		b = append(b, make([]byte, binary.BigEndian.Uint32(b)&0xffffff)...)
		if _, err := io.ReadFull(c.Conn, b[4:]); err != nil {
			return 0, err
		}
		if isGuest(b[4:]) {
			c.guest.Store(true)
			c.Conn.Close()
			return 0, errGuest
		}
		c.rest = b
	}
	n := copy(p, c.rest)
	c.rest = c.rest[n:]
	return n, nil
}

// isGuest looks for a session setup answer with the guest or anonymous flag.
func isGuest(b []byte) bool {
	const header, sessionSetup, guestOrNull = 64, 1, 3
	for len(b) >= header+4 {
		if binary.LittleEndian.Uint16(b[12:]) == sessionSetup && binary.LittleEndian.Uint16(b[header+2:])&guestOrNull != 0 {
			return true
		}
		next := binary.LittleEndian.Uint32(b[20:]) // where the next answer in the message starts
		if next == 0 || uint64(next) >= uint64(len(b)) {
			return false
		}
		b = b[next:]
	}
	return false
}
