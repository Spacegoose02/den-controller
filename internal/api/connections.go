package api

import (
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/Spacegoose02/den-controller/internal/connections"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

func init() {
	feature(func(s *Server, h route) {
		m := connections.New(s.Ctx, s.DB, s.Vault)
		s.onLock = append(s.onLock, func() { m.EndTerminals(0, "the vault was locked") })
		c := &connAPI{s, m}
		h("GET /api/connections", member, func(http.ResponseWriter, *http.Request) (any, error) { return m.List() })
		h("POST /api/connections/scan", confirmed, c.scan)
		h("POST /api/connections/key", confirmed, c.newKey)
		h("POST /api/connections", confirmed, c.save)
		h("PUT /api/connections/{id}", confirmed, c.save)
		h("DELETE /api/connections/{id}", confirmed, c.remove)

		// Opening a terminal needs a fresh confirmation and an open vault. The
		// page then attaches to it once, with the ID it got and its own session.
		h("POST /api/connections/{id}/terminal", confirmed, c.open)
		h("GET /api/terminals/{id}", member, c.attach)

		// Files are only ever read. Each request needs an open vault.
		h("GET /api/connections/{id}/shares", member, c.shares)
		h("GET /api/connections/{id}/files", member, c.files)
		h("GET /api/connections/{id}/file", member, c.file)
	})
}

type connAPI struct {
	s *Server
	m *connections.Manager
}

func gone(err error) error {
	if errors.Is(err, connections.ErrNotFound) {
		return fail(404, "not_found", err.Error())
	}
	return err
}

// asks reports whether err is a question for the owner, not an attempt that failed.
func asks(err error) bool {
	return errors.Is(err, vault.ErrLocked) || errors.Is(err, vault.ErrNoPassphrase)
}

func where(c connections.Connection) string {
	return fmt.Sprintf("%s as %s at %s port %d", strings.ToUpper(c.Kind), c.User, c.Host, c.Port)
}

func (c *connAPI) scan(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Host string
		Port int
	}
	if err := read(r, &in); err != nil {
		return nil, err
	}
	return connections.Scan(r.Context(), in.Host, in.Port)
}

func (c *connAPI) newKey(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, public, err := c.m.NewKey(session(r).ID)
	return map[string]string{"id": id, "public": public}, err
}

func (c *connAPI) save(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in connections.Input
	if err := read(r, &in); err != nil {
		return nil, err
	}
	id, action, before := r.PathValue("id"), "Add connection", ""
	var old connections.Connection
	if id != "" {
		var err error
		if old, err = c.m.Get(id); err != nil {
			return nil, gone(err)
		}
		action, before = "Change connection", ", was "+old.Name+", "+where(old)
	}
	out, err := c.m.Save(r.Context(), session(r).ID, id, in)
	if asks(err) {
		return nil, err
	}
	detail := where(out) + before
	if id != "" && old.Fingerprint != out.Fingerprint {
		detail += ", host key changed from " + old.Fingerprint
	}
	c.s.note(r, "", action, out.Name, err, detail)
	return out, gone(err)
}

func (c *connAPI) remove(_ http.ResponseWriter, r *http.Request) (any, error) {
	old, err := c.m.Get(r.PathValue("id"))
	if err != nil {
		return nil, gone(err)
	}
	err = c.m.Remove(old.ID)
	c.s.note(r, "", "Remove connection", old.Name, err, where(old))
	return nil, gone(err)
}

func (c *connAPI) open(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct{ Cols, Rows int }
	if err := read(r, &in); err != nil {
		return nil, err
	}
	old, err := c.m.Get(r.PathValue("id"))
	if err != nil {
		return nil, gone(err)
	}
	t, err := c.m.Open(r.Context(), session(r).ID, old.ID, in.Cols, in.Rows)
	if asks(err) {
		return nil, err
	}
	c.s.note(r, "", "Open terminal", old.Name, err, where(old))
	if err != nil {
		return nil, gone(err)
	}
	return map[string]string{"id": t.ID}, nil
}

func (c *connAPI) attach(w http.ResponseWriter, r *http.Request) (any, error) {
	// WebSockets are exempt from the browser's same-origin rule, so only our
	// own page may connect. The library also accepts requests with no Origin.
	if r.Header.Get("Origin") == "" {
		return nil, fail(403, "cross_site", "this request didn't come from the controller's own page")
	}
	cookie, err := r.Cookie(c.s.cookieName(r))
	if err != nil {
		return nil, err
	}
	opt := &websocket.AcceptOptions{}
	if u, err := url.Parse(c.s.Origin); err == nil && u.Host != "" {
		opt.OriginPatterns = []string{u.Scheme + "://" + u.Host} // a proxy may have changed the Host
	}
	ses := session(r)
	t, err := c.m.Attach(ses.ID, r.PathValue("id"))
	if err != nil {
		return nil, gone(err)
	}
	ws, err := websocket.Accept(w, r, opt)
	if err != nil {
		c.m.Drop(t, "the page never connected")
		return handled, nil // Accept has answered
	}
	why := c.m.Serve(r.Context(), t, ws, func(typed bool) bool {
		now, err := c.s.Auth.Check(cookie.Value, typed)
		return err == nil && now.ID == ses.ID
	})
	c.s.note(r, "", "Close terminal", t.Connection.Name, nil, fmt.Sprintf("open for %s, %s", time.Since(t.Opened).Round(time.Second), why))
	return handled, nil
}

func (c *connAPI) shares(_ http.ResponseWriter, r *http.Request) (any, error) {
	f, err := c.m.Files(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, gone(err)
	}
	defer f.Close()
	return f.Shares()
}

func (c *connAPI) files(_ http.ResponseWriter, r *http.Request) (any, error) {
	f, err := c.m.Files(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, gone(err)
	}
	defer f.Close()
	q := r.URL.Query()
	list, more, err := f.List(r.Context(), q.Get("share"), q.Get("path"))
	return map[string]any{"entries": list, "more": more}, err
}

// file downloads a file. With check=1 it only looks whether that would work,
// so that the page can ask for the passphrase before the browser takes over.
func (c *connAPI) file(w http.ResponseWriter, r *http.Request) (any, error) {
	f, err := c.m.Files(r.Context(), r.PathValue("id"))
	if err != nil {
		return nil, gone(err)
	}
	defer f.Close()
	q := r.URL.Query()
	share, path := q.Get("share"), q.Get("path")
	x, st, err := f.Open(r.Context(), share, path)
	if err != nil {
		return nil, err
	}
	defer x.Close()
	if q.Get("check") == "1" {
		return map[string]any{"size": st.Size()}, nil
	}
	h := w.Header()
	name := path[strings.LastIndex(path, "/")+1:]
	d := mime.FormatMediaType("attachment", map[string]string{"filename": name})
	if d == "" {
		d = "attachment"
	}
	// Always a download, never a page: the file could be anything.
	h.Set("Content-Disposition", d)
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	n, err := send(w, io.LimitReader(x, st.Size()))
	if err == nil && n < st.Size() {
		err = errors.New("the file got shorter during the download")
	}
	if err != nil {
		err = fmt.Errorf("stopped after %d of %d bytes: %w", n, st.Size(), err)
	}
	c.s.note(r, "", "Download file", share+"/"+path+" from "+f.Connection.Name, err, fmt.Sprintf("%d bytes", n))
	if err != nil {
		panic(http.ErrAbortHandler) // so that the browser sees a broken download
	}
	return handled, nil
}

// send copies x to the browser. The server's usual time limits are for whole
// requests, so a big file gets a new limit for every piece instead.
func send(w http.ResponseWriter, x io.Reader) (n int64, err error) {
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Time{})
	b := make([]byte, 1<<20)
	for {
		k, err := x.Read(b)
		if k > 0 {
			rc.SetWriteDeadline(time.Now().Add(time.Minute))
			w, err := w.Write(b[:k])
			n += int64(w)
			if err != nil {
				return n, err
			}
		}
		if err == io.EOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}
