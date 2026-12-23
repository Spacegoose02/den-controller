package connections

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/Spacegoose02/den-controller/internal/sshx"
	"github.com/Spacegoose02/den-controller/internal/systems"
)

const (
	MaxTerminals = 8
	attachWithin = 20 * time.Second
	// checkEvery is how often a terminal makes sure its owner is still signed in.
	checkEvery = 5 * time.Second
	pingEvery  = 30 * time.Second
	sendWithin = 30 * time.Second
)

// Terminal is a shell on a server, tied to the session that opened it.
type Terminal struct {
	ID         string
	Connection Connection
	Opened     time.Time

	session  int64
	client   *sshx.Client
	shell    *sshx.Shell
	attached bool
	once     sync.Once
	// ended is closed when something other than the terminal itself ends it, after why is set.
	ended chan struct{}
	why   string
}

func (t *Terminal) end(why string) {
	t.once.Do(func() {
		t.why = why
		close(t.ended)
		t.client.Close()
	})
}

func size(cols, rows int) (int, int) {
	return min(max(cols, 2), 1000), min(max(rows, 1), 1000)
}

// Open signs in and starts a shell. The page has a few seconds to attach to
// it, once, from the same session.
func (m *Manager) Open(ctx context.Context, session int64, id string, cols, rows int) (*Terminal, error) {
	c, s, err := m.credential(id, SSH)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	if len(m.terms)+m.opening >= MaxTerminals {
		m.mu.Unlock()
		return nil, input("%d terminals are open already: close one first", MaxTerminals)
	}
	m.opening++
	m.mu.Unlock()
	opened := false
	defer func() {
		if !opened {
			m.mu.Lock()
			m.opening--
			m.mu.Unlock()
		}
	}()
	cl, err := dialSSH(ctx, c, s)
	if err != nil {
		return nil, err
	}
	cols, rows = size(cols, rows)
	sctx, cancel := context.WithTimeout(ctx, attachWithin)
	defer cancel()
	sh, err := cl.Shell(sctx, cols, rows)
	if err != nil {
		cl.Close()
		return nil, input("the server didn't start a shell: %w", err)
	}
	t := &Terminal{ID: newID(24), Connection: c, Opened: time.Now(), session: session, client: cl, shell: sh, ended: make(chan struct{})}
	m.mu.Lock()
	opened = true
	m.opening--
	m.terms[t.ID] = t
	m.mu.Unlock()
	// The vault may have been locked by hand while this was connecting.
	if err := m.vault.Ready(); err != nil {
		m.Drop(t, "the vault was locked")
		return nil, err
	}
	time.AfterFunc(attachWithin, func() {
		m.mu.Lock()
		late := !t.attached
		if late {
			delete(m.terms, t.ID)
		}
		m.mu.Unlock()
		if late {
			t.end("the page never connected")
		}
	})
	return t, nil
}

// Attach hands out a terminal, only once and only to the session that opened it.
func (m *Manager) Attach(session int64, id string) (*Terminal, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.terms[id]
	if t == nil || t.attached || t.session != session {
		return nil, ErrNotFound
	}
	t.attached = true
	return t, nil
}

// Drop ends a terminal and forgets it.
func (m *Manager) Drop(t *Terminal, why string) {
	m.mu.Lock()
	delete(m.terms, t.ID)
	m.mu.Unlock()
	t.end(why)
}

// EndTerminals ends the terminals of one session, or all of them for 0.
func (m *Manager) EndTerminals(session int64, why string) {
	m.endTerminals(why, func(t *Terminal) bool { return session == 0 || t.session == session })
}

func (m *Manager) endTerminals(why string, which func(*Terminal) bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, t := range m.terms {
		if which(t) {
			delete(m.terms, id)
			go t.end(why)
		}
	}
}

// Serve connects the page to the shell until either ends, and returns why.
// alive reports whether the owner is still signed in. typed is true when they
// used the keyboard since the last call: output alone must not keep an
// unattended session alive.
func (m *Manager) Serve(ctx context.Context, t *Terminal, ws *websocket.Conn, alive func(typed bool) bool) (reason string) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() {
		m.Drop(t, reason)
		ws.Close(websocket.StatusNormalClosure, reason) // tells the page why
	}()
	ws.SetReadLimit(256 << 10)
	why := make(chan string, 2)
	var typed atomic.Bool

	go func() { // the shell's output
		b := make([]byte, 32<<10)
		for {
			n, err := t.shell.Out.Read(b)
			if n > 0 {
				w, done := context.WithTimeout(ctx, sendWithin)
				e := ws.Write(w, websocket.MessageBinary, b[:n])
				done()
				if e != nil {
					why <- "the page disconnected"
					return
				}
			}
			if err != nil {
				why <- "the shell ended"
				return
			}
		}
	}()
	go func() { // the owner's keys, and size changes as text
		for {
			kind, b, err := ws.Read(ctx)
			if err != nil {
				why <- "the page disconnected"
				return
			}
			if kind == websocket.MessageText {
				var in struct{ Cols, Rows int }
				if json.Unmarshal(b, &in) == nil && in.Cols > 0 && in.Rows > 0 {
					t.shell.Resize(size(in.Cols, in.Rows))
				}
				continue
			}
			typed.Store(true)
			if _, err := t.shell.In.Write(b); err != nil {
				return // the output side says why
			}
		}
	}()
	go func() { // keeps proxies from closing a quiet connection
		tick := time.NewTicker(pingEvery)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				p, done := context.WithTimeout(ctx, sendWithin)
				ws.Ping(p)
				done()
			}
		}
	}()

	tick := time.NewTicker(checkEvery)
	defer tick.Stop()
	for {
		select {
		case w := <-why:
			select {
			case <-t.ended: // the real reason, which also ended the shell
				return t.why
			default:
				return w
			}
		case <-t.ended:
			return t.why
		case <-m.root.Done():
			return "the controller stopped"
		case <-tick.C:
			if !alive(typed.Swap(false)) {
				return "you were signed out"
			}
		}
	}
}

// Scan reads the host key of a server that isn't trusted yet.
func Scan(ctx context.Context, host string, port int) (sshx.HostKey, error) {
	h, err := CleanHost(host)
	if err != nil {
		return sshx.HostKey{}, err
	}
	if port, err = CleanPort(SSH, port); err != nil {
		return sshx.HostKey{}, err
	}
	k, err := sshx.Scan(ctx, h, port)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return k, err
		}
		return k, systems.InputError{Err: err}
	}
	return k, nil
}
