package main

import (
	"context"
	"crypto/rand"
	"embed"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"sync"
	"time"
)

//go:embed page
var pageFiles embed.FS

// page is a small site on this computer only, for choosing the address. The
// random path keeps other programs and web pages out.
type page struct {
	file string
	host string
	base string
	open func(string) (bool, error)

	mu      sync.Mutex
	address string
	first   result
	viewers int
	left    chan struct{} // a viewer went away, or the first one never came
}

func servePage(file, address string, first result) error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	p := &page{file: file, host: l.Addr().String(), base: "/" + rand.Text(), open: openWindow,
		address: address, first: first, left: make(chan struct{}, 1)}
	srv := &http.Server{Handler: p.handler(), ReadHeaderTimeout: 10 * time.Second}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(l) }()
	if _, err := openWindow("http://" + p.host + p.base + "/"); err != nil {
		return err
	}
	time.AfterFunc(2*time.Minute, p.nudge)
	for {
		select {
		case err := <-done:
			return err
		case <-p.left:
			// Reloading the page also drops the connection for a moment.
			time.Sleep(3 * time.Second)
			p.mu.Lock()
			n := p.viewers
			p.mu.Unlock()
			if n == 0 {
				return srv.Close()
			}
		}
	}
}

func (p *page) nudge() {
	select {
	case p.left <- struct{}{}:
	default:
	}
}

func (p *page) handler() http.Handler {
	files, err := fs.Sub(pageFiles, "page")
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServerFS(files))
	mux.HandleFunc("GET /state", func(w http.ResponseWriter, _ *http.Request) {
		p.mu.Lock()
		defer p.mu.Unlock()
		writeJSON(w, map[string]any{"address": p.address, "state": p.first.State, "message": p.first.Message, "version": version})
	})
	// The page holds this open, so the app knows when its window is closed.
	mux.HandleFunc("GET /alive", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.viewers++
		p.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		http.NewResponseController(w).Flush()
		<-r.Context().Done()
		p.mu.Lock()
		p.viewers--
		p.mu.Unlock()
		p.nudge()
	})
	mux.HandleFunc("POST /connect", p.connect)
	inner := http.StripPrefix(p.base, mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		if r.Host != p.host {
			http.Error(w, "wrong host", http.StatusMisdirectedRequest)
			return
		}
		inner.ServeHTTP(w, r)
	})
}

func (p *page) connect(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Address string `json:"address"`
		// Anyway opens the address even though the check found a problem.
		Anyway bool `json:"anyway"`
	}
	if r.Header.Get("Content-Type") != "application/json" || json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in) != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	origin, err := normalize(in.Address)
	if err != nil {
		writeJSON(w, result{State: "error", Message: err.Error()})
		return
	}
	res := result{State: "ok"}
	if !in.Anyway {
		ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
		defer cancel()
		res = probe(ctx, nil, origin)
	}
	if res.State != "ok" {
		writeJSON(w, res)
		return
	}
	if err := saveConfig(p.file, config{Address: origin}); err != nil {
		writeJSON(w, result{State: "error", Message: "The address can't be saved: " + err.Error()})
		return
	}
	own, err := p.open(origin)
	if err != nil {
		writeJSON(w, result{State: "error", Message: "The controller can't be opened: " + err.Error()})
		return
	}
	p.mu.Lock()
	p.address, p.first = origin, result{}
	p.mu.Unlock()
	if !own {
		res.State, res.Message = "tab", "Opened in your usual browser. To get a window of its own, install Chrome, Edge, Chromium, Brave or Vivaldi."
	}
	writeJSON(w, res)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
