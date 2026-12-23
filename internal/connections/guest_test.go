package connections

import (
	"encoding/binary"
	"io"
	"net"
	"testing"
)

// answer is one SMB2 message: a header and the start of its body.
func answer(command, flags uint16, next uint32) []byte {
	b := make([]byte, 72)
	binary.LittleEndian.PutUint16(b[12:], command)
	binary.LittleEndian.PutUint32(b[20:], next)
	binary.LittleEndian.PutUint16(b[66:], flags)
	return b
}

func TestNoGuest(t *testing.T) {
	for name, x := range map[string]struct {
		msg   []byte
		guest bool
	}{
		"user":          {answer(1, 0, 0), false},
		"encrypted":     {answer(1, 4, 0), false},
		"guest":         {answer(1, 1, 0), true},
		"anonymous":     {answer(1, 2, 0), true},
		"other command": {answer(3, 1, 0), false},
		"hidden behind": {append(answer(3, 0, 72), answer(1, 1, 0)...), true},
		"short":         {make([]byte, 10), false},
	} {
		a, b := net.Pipe()
		go func() {
			b.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(x.msg))), x.msg...))
			b.Close()
		}()
		c := &noGuest{Conn: a}
		got, err := io.ReadAll(c)
		if c.guest.Load() != x.guest {
			t.Errorf("%s: guest is %v, %v", name, c.guest.Load(), err)
		}
		if !x.guest && (err != nil || string(got[4:]) != string(x.msg)) {
			t.Errorf("%s: the message changed: %v", name, err)
		}
	}
}
