package connections

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cloudsoda/go-smb2"

	"github.com/Spacegoose02/den-controller/internal/systems"
)

const (
	smbConnectFor = 20 * time.Second
	// MaxEntries is how many entries of one folder are listed.
	MaxEntries = 5000
)

// Files is a signed-in SMB session. It only ever reads.
type Files struct {
	Connection Connection
	s          *smb2.Session
	conn       net.Conn
	stop       func() bool
}

// Files opens a connection's shares. The session ends with ctx or Close.
func (m *Manager) Files(ctx context.Context, id string) (*Files, error) {
	c, s, err := m.credential(id, SMB)
	if err != nil {
		return nil, err
	}
	return dialSMB(ctx, c, s)
}

func dialSMB(ctx context.Context, c Connection, s secret) (*Files, error) {
	dctx, cancel := context.WithTimeout(ctx, smbConnectFor)
	defer cancel()
	tcp, err := (&net.Dialer{}).DialContext(dctx, "tcp", net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) {
			err = op.Err
		}
		return nil, input("can't connect to %s: %w", c.Host, err)
	}
	conn := &noGuest{Conn: tcp}
	stopDial := context.AfterFunc(dctx, func() { conn.Close() })
	user, domain := c.User, ""
	if d, u, ok := strings.Cut(c.User, `\`); ok {
		user, domain = u, d
	}
	d := smb2.Dialer{
		// Signing proves that the server knows the password too, and that
		// nobody changes files on the way. Guest sessions can't sign.
		Negotiator: smb2.Negotiator{RequireMessageSigning: true},
		Initiator:  &smb2.NTLMInitiator{User: user, Domain: domain, Password: s.Password},
	}
	ses, err := d.DialConn(dctx, conn, c.Host)
	if !stopDial() && err == nil {
		err = dctx.Err()
	}
	conn.done.Store(true)
	if conn.guest.Load() {
		err = errGuest
	}
	if err != nil {
		conn.Close()
		if dctx.Err() != nil {
			return nil, input("%s didn't finish signing in: %w", c.Host, dctx.Err())
		}
		return nil, friendly(err)
	}
	return &Files{Connection: c, s: ses.WithContext(ctx), conn: conn, stop: context.AfterFunc(ctx, func() { conn.Close() })}, nil
}

func (f *Files) Close() {
	f.stop()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	f.s.WithContext(ctx).Logoff()
	f.conn.Close()
}

// friendly turns the usual SMB errors into something the owner can act on.
func friendly(err error) error {
	var r *smb2.ResponseError
	var bad *smb2.InvalidResponseError
	switch {
	case errors.As(err, &r):
		switch r.Code {
		case 0xC000006D, 0xC0000064, 0xC000006A: // logon failure, no such user, wrong password
			return input("the server refused the login: check the user name and the password")
		case 0xC0000072, 0xC0000234, 0xC0000071, 0xC0000224: // disabled, locked out, expired, must change
			return input("the server won't let this user in: the account is disabled, locked or has an expired password")
		case 0xC0000022:
			return input("this user may not open that")
		case 0xC00000CC:
			return input("the server has no share with that name")
		}
	case errors.Is(err, errGuest), errors.As(err, &bad) && (strings.Contains(bad.Message, "guest") || strings.Contains(bad.Message, "anonymous")):
		return input("the server doesn't know this user and offered guest access instead. Guest access has no protection against tampering, so use a user that exists on the server")
	case errors.Is(err, fs.ErrPermission):
		return input("this user may not open that")
	case errors.Is(err, fs.ErrNotExist):
		return input("that file or folder isn't there any more")
	}
	return systems.InputError{Err: fmt.Errorf("the server's answer: %w", err)}
}

// Shares lists the names of the shares, without the server's internal ones.
func (f *Files) Shares() ([]string, error) {
	all, err := f.s.ListSharenames()
	if err != nil {
		return nil, friendly(err)
	}
	out := []string{}
	for _, n := range all {
		if u := strings.ToUpper(n); u != "IPC$" && u != "PRINT$" && printable(n) {
			out = append(out, n)
		}
	}
	slices.SortFunc(out, byName)
	return out, nil
}

func byName(a, b string) int {
	return strings.Compare(strings.ToLower(a), strings.ToLower(b))
}

type Entry struct {
	Name     string `json:"name"`
	Folder   bool   `json:"folder"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
}

// cleanPath accepts a path inside a share, with slashes, and returns it the
// way SMB writes it. "" is the share itself.
func cleanPath(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	parts := strings.Split(p, "/")
	for _, x := range parts {
		// A colon would open a file's hidden streams.
		if x == "" || x == "." || x == ".." || strings.ContainsAny(x, "\\:\x00") {
			return "", input("that path isn't valid")
		}
	}
	return strings.Join(parts, `\`), nil
}

func (f *Files) mount(share, p string) (*smb2.Share, string, error) {
	if share == "" || len(share) > 255 || strings.ContainsAny(share, "\\/:\x00") {
		return nil, "", input("that share name isn't valid")
	}
	p, err := cleanPath(p)
	if err != nil {
		return nil, "", err
	}
	s, err := f.s.Mount(share)
	if err != nil {
		return nil, "", friendly(err)
	}
	return s, p, nil
}

// List returns a folder's entries, folders first. more is true when there are
// more than MaxEntries.
func (f *Files) List(ctx context.Context, share, path string) (out []Entry, more bool, err error) {
	s, p, err := f.mount(share, path)
	if err != nil {
		return nil, false, err
	}
	d, err := s.WithContext(ctx).Open(p)
	if err != nil {
		return nil, false, friendly(err)
	}
	defer d.Close()
	list, err := d.Readdir(MaxEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, false, friendly(err)
	}
	if len(list) > MaxEntries {
		list, more = list[:MaxEntries], true
	}
	out = []Entry{}
	for _, i := range list {
		if n := i.Name(); n != "." && n != ".." {
			e := Entry{Name: n, Folder: i.IsDir(), Modified: i.ModTime().Unix()}
			if !e.Folder {
				e.Size = i.Size()
			}
			out = append(out, e)
		}
	}
	slices.SortFunc(out, func(a, b Entry) int {
		if a.Folder != b.Folder {
			if a.Folder {
				return -1
			}
			return 1
		}
		return byName(a.Name, b.Name)
	})
	return out, more, nil
}

// Open opens a file for reading.
func (f *Files) Open(ctx context.Context, share, path string) (io.ReadCloser, fs.FileInfo, error) {
	s, p, err := f.mount(share, path)
	if err != nil {
		return nil, nil, err
	}
	if p == "" {
		return nil, nil, input("choose a file")
	}
	x, err := s.WithContext(ctx).Open(p)
	if err != nil {
		return nil, nil, friendly(err)
	}
	st, err := x.Stat()
	if err == nil && !st.Mode().IsRegular() {
		err = input("only files can be downloaded")
	} else if err != nil {
		err = friendly(err)
	}
	if err != nil {
		x.Close()
		return nil, nil, err
	}
	return x, st, nil
}
