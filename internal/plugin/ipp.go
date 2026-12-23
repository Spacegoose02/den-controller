package plugin

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// A small client for the Internet Printing Protocol (RFC 8010 and 8011), the
// standard that nearly every network printer speaks.

// IPP operations. Monitoring uses only the two that start with Get.
const (
	ippCancelJob    = 0x0008
	ippGetJobs      = 0x000a
	ippGetPrinter   = 0x000b
	ippPause        = 0x0010
	ippResume       = 0x0011
	ippIdentify     = 0x003c
	ippTagOperation = 0x01
	ippTagJob       = 0x02
	ippTagEnd       = 0x03
	ippTagPrinter   = 0x04
	ippInteger      = 0x21
	ippBoolean      = 0x22
	ippEnum         = 0x23
	ippTextLang     = 0x35
	ippNameLang     = 0x36
	ippBegin        = 0x34 // a collection
	ippEnd          = 0x37
	ippName         = 0x42
	ippKeyword      = 0x44
	ippURI          = 0x45
	ippCharset      = 0x47
	ippLanguage     = 0x48
)

// ippAttr is one attribute of a request. Its values are strings, ints or bools.
type ippAttr struct {
	tag    byte
	name   string
	values []any
}

// ippGroup holds the attributes of a printer or a job.
type ippGroup struct {
	tag   byte
	attrs map[string][]any
}

func (g ippGroup) texts(name string) (out []string) {
	for _, v := range g.attrs[name] {
		s, _ := v.(string)
		out = append(out, s)
	}
	return out
}

func (g ippGroup) text(name string) string {
	if t := g.texts(name); len(t) > 0 {
		return short(t[0])
	}
	return ""
}

func (g ippGroup) ints(name string) (out []int) {
	for _, v := range g.attrs[name] {
		n, ok := v.(int)
		if !ok {
			n = -2 // unknown
		}
		out = append(out, n)
	}
	return out
}

func (g ippGroup) int(name string) int {
	if n := g.ints(name); len(n) > 0 {
		return n[0]
	}
	return 0
}

// ippError is a printer's refusal.
type ippError struct {
	status int
	text   string
}

func (e *ippError) Error() string {
	switch {
	case e.status >= 0x0401 && e.status <= 0x0403:
		return "the printer didn't allow this"
	case e.status == 0x0406:
		return "the printer doesn't know this any more"
	case e.status == 0x0501:
		return "this printer can't do that"
	case e.text != "":
		return "the printer said: " + short(e.text)
	}
	return fmt.Sprintf("the printer answered with an error (IPP %#04x)", e.status)
}

func ippEncode(version uint16, op int, attrs []ippAttr) []byte {
	var b bytes.Buffer
	u16 := func(n int) { _ = binary.Write(&b, binary.BigEndian, uint16(n)) }
	u16(int(version))
	u16(op)
	u16(0)
	u16(1) // the request's number
	b.WriteByte(ippTagOperation)
	for _, a := range attrs {
		for i, v := range a.values {
			b.WriteByte(a.tag)
			name := a.name
			if i > 0 {
				name = "" // another value of the same attribute
			}
			u16(len(name))
			b.WriteString(name)
			switch v := v.(type) {
			case int:
				u16(4)
				_ = binary.Write(&b, binary.BigEndian, int32(v))
			case bool:
				u16(1)
				if v {
					b.WriteByte(1)
				} else {
					b.WriteByte(0)
				}
			case string:
				u16(len(v))
				b.WriteString(v)
			}
		}
	}
	b.WriteByte(ippTagEnd)
	return b.Bytes()
}

var errNotIPP = errors.New("this doesn't look like a printer, or network printing (IPP) is turned off on it")

func ippDecode(b []byte) (status int, groups []ippGroup, err error) {
	if len(b) < 9 || b[0] < 1 || b[0] > 2 {
		return 0, nil, errNotIPP
	}
	status = int(binary.BigEndian.Uint16(b[2:]))
	b = b[8:]
	take := func() ([]byte, bool) {
		if len(b) < 2 {
			return nil, false
		}
		n := int(binary.BigEndian.Uint16(b))
		if n > 0x7fff || len(b) < 2+n {
			return nil, false
		}
		v := b[2 : 2+n]
		b = b[2+n:]
		return v, true
	}
	last, depth := "", 0
	for len(b) > 0 {
		tag := b[0]
		b = b[1:]
		if tag == ippTagEnd {
			return status, groups, nil
		}
		if tag < 0x10 {
			groups = append(groups, ippGroup{tag, map[string][]any{}})
			last, depth = "", 0
			continue
		}
		name, ok := take()
		if !ok {
			break
		}
		raw, ok := take()
		if !ok || len(groups) == 0 {
			break
		}
		// Collections describe things like paper sizes, which nothing here needs.
		switch tag {
		case ippBegin:
			depth++
			continue
		case ippEnd:
			depth--
			continue
		}
		if depth > 0 {
			continue
		}
		if len(name) > 0 {
			last = string(name)
		}
		var v any
		switch {
		case tag < 0x20: // unknown or no value
			v = nil
		case tag == ippInteger || tag == ippEnum:
			if len(raw) != 4 {
				return 0, nil, errNotIPP
			}
			v = int(int32(binary.BigEndian.Uint32(raw)))
		case tag == ippBoolean:
			v = len(raw) == 1 && raw[0] != 0
		case tag == ippTextLang || tag == ippNameLang:
			v = ""
			if len(raw) >= 2 {
				if n := 2 + int(binary.BigEndian.Uint16(raw)); len(raw) >= n+2 {
					v = strings.ToValidUTF8(string(raw[n+2:]), "")
				}
			}
		default:
			v = strings.ToValidUTF8(string(raw), "")
		}
		g := groups[len(groups)-1]
		g.attrs[last] = append(g.attrs[last], v)
	}
	return 0, nil, errNotIPP // cut off
}

// Where printers answer. The first is the standard one.
var ippPaths = []string{"/ipp/print", "/ipp/printer", "/ipp", "/"}

// ipp runs an operation on the printer and returns the groups of its answer.
func ipp(ctx context.Context, c *Client, op int, user string, attrs ...ippAttr) ([]ippGroup, error) {
	if user == "" {
		user = self
	}
	for _, path := range ippPaths {
		uri := strings.Replace(c.Base, "http", "ipp", 1) + path // https becomes ipps
		all := append([]ippAttr{
			{ippCharset, "attributes-charset", []any{"utf-8"}},
			{ippLanguage, "attributes-natural-language", []any{"en"}},
			{ippURI, "printer-uri", []any{uri}},
		}, attrs...)
		// Some printers insist on this order: what the operation is about, then who asks.
		at := 3
		if len(attrs) > 0 && attrs[0].name == "job-id" {
			at = 4
		}
		all = append(all[:at:at], append([]ippAttr{{ippName, "requesting-user-name", []any{user}}}, all[at:]...)...)

		var status int
		var groups []ippGroup
		for _, version := range []uint16{0x0200, 0x0101} {
			groups = nil
			b, err := c.Do(ctx, "POST", path, http.Header{"Content-Type": {"application/ipp"}}, bytes.NewReader(ippEncode(version, op, all)))
			var http *StatusError
			switch {
			case errors.Is(err, ErrAuth):
				return nil, errors.New("the printer wants a password for this, so use the printer's own page")
			case errors.As(err, &http):
				status = 0x0406
			case err != nil:
				return nil, err
			default:
				if status, groups, err = ippDecode(b); err != nil {
					status = 0x0406 // a web page, not a printer
				}
			}
			if status != 0x0503 { // it doesn't know this version
				break
			}
		}
		if status < 0x0100 {
			return groups, nil
		}
		// Not found: the wrong path, unless the printer says it about a job.
		if status == 0x0406 && (groups == nil || op != ippCancelJob) {
			continue
		}
		e := &ippError{status: status}
		for _, g := range groups {
			if t := g.text("status-message"); t != "" {
				e.text = t
			}
		}
		return nil, e
	}
	return nil, errNotIPP
}
