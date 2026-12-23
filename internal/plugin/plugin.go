// Package plugin defines what a connected system looks like to the rest of
// the controller, and the safe HTTP client every plugin uses.
package plugin

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// Field is one credential the owner types in when adding a system.
type Field struct {
	Name   string `json:"name"`
	Label  string `json:"label"`
	Help   string `json:"help"`
	Secret bool   `json:"secret"`
	// Optional is only for AutoControl.
	Optional bool `json:"optional,omitempty"`
}

// Kind describes a type of system.
type Kind struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Example string   `json:"example"` // sample address
	Setup   []string `json:"setup"`   // how to make a read-only credential
	Fields  []Field  `json:"fields"`
	// Script is for systems whose credential is easiest to make by pasting
	// commands into a terminal. It is shown below the setup steps.
	Script string `json:"script,omitempty"`

	// Control is nil for systems the controller can only watch.
	Control *Control `json:"control"`

	// Server marks a machine that a shutdown can include: it runs other things
	// and takes a restricted SSH key. Leave it off for firewalls and switches.
	Server bool `json:"-"`

	// ReadOnly checks what the credential may do. It returns ErrTooPowerful
	// when it can change things and ErrUnverified when the system won't say.
	ReadOnly func(context.Context, *Client) error `json:"-"`
	// Updates lists what has a newer version. With now set, the system checks
	// again first, if a read-only credential can ask for that.
	Updates func(ctx context.Context, c *Client, now bool) (*Updates, error) `json:"-"`
	// Logs is nil for systems whose logs can't be read.
	Logs *Logs `json:"-"`
	// Fetch reads the current state.
	Fetch func(context.Context, *Client) (*Snapshot, error) `json:"-"`
	// Disks reads disk health that Fetch leaves out because it is slow or
	// wakes sleeping disks. It runs every few hours. now is the latest state.
	Disks func(ctx context.Context, c *Client, now *Snapshot) (*Snapshot, error) `json:"-"`
}

// HasSecret tells whether watching or controlling this kind of system ever
// sends it a secret, and so whether the connection should be encrypted.
func (k Kind) HasSecret() bool {
	secret := func(f Field) bool { return f.Secret }
	return slices.ContainsFunc(k.Fields, secret) || k.Control != nil && slices.ContainsFunc(k.Control.Fields, secret)
}

var kinds []Kind

// Register adds a type of system. Call it from init in the file that defines it.
func Register(k Kind) {
	for _, old := range kinds {
		if old.ID == k.ID {
			panic("plugin: two kinds are called " + k.ID)
		}
	}
	kinds = append(kinds, k)
}

// Kinds lists every type of system by name.
func Kinds() []Kind {
	out := slices.Clone(kinds)
	slices.SortFunc(out, func(a, b Kind) int { return strings.Compare(a.Name, b.Name) })
	return out
}

type Node struct {
	Name   string  `json:"name"`
	Online bool    `json:"online"`
	CPU    float64 `json:"cpu"`    // percent, -1 unknown
	Memory float64 `json:"memory"` // percent, -1 unknown
	Uptime int64   `json:"uptime"` // seconds, 0 unknown
	Temp   int     `json:"temp"`   // °C of the processor, 0 unknown
	Note   string  `json:"note,omitempty"`
}

type Guest struct {
	ID     string `json:"id"` // what Control.Act takes
	Name   string `json:"name"`
	Kind   string `json:"kind"` // container, vm, lxc, app, game, printer or job
	Node   string `json:"node,omitempty"`
	State  string `json:"state"` // running, stopped, paused, waiting or problem
	Detail string `json:"detail,omitempty"`
	Update bool   `json:"update,omitempty"`
	// Actions are the ones that make sense in this state.
	Actions []string `json:"actions,omitempty"`
}

type Store struct {
	Name   string  `json:"name"`
	Kind   string  `json:"kind"` // array, disk, parity, cache or storage
	Node   string  `json:"node,omitempty"`
	Used   float64 `json:"used"`  // bytes
	Total  float64 `json:"total"` // bytes, 0 unknown
	Temp   int     `json:"temp"`  // °C, 0 unknown
	State  string  `json:"state"` // ok, warn, bad or idle
	Detail string  `json:"detail,omitempty"`
}

// Array is a storage array that can be stopped apart from its server.
type Array struct {
	State string `json:"state"` // started, stopped or other
	// Busy says what stopping it would interrupt, such as "a parity check (40%)".
	Busy string `json:"busy,omitempty"`
}

// Supply is a printer's ink, toner or waste container.
type Supply struct {
	Name   string  `json:"name"`
	Level  float64 `json:"level"`           // percent left, or percent full for waste; -1 unknown
	Waste  bool    `json:"waste,omitempty"` // it fills up instead of running out
	State  string  `json:"state"`           // ok, warn, bad or idle
	Detail string  `json:"detail,omitempty"`
}

type Issue struct {
	Level string `json:"level"` // warn or bad
	Text  string `json:"text"`
	// About sorts issues, so that the owner can choose which ones reach the phone.
	About string `json:"about"`
	// Key stays the same while the numbers in Text change.
	Key string `json:"key"`
}

// What an issue can be about.
const (
	AboutState = "state" // a machine that is off or can't be reached
	AboutDisk  = "disk"
	AboutTemp  = "temp"
	AboutSpace = "space"
	AboutUPS   = "ups"
	AboutGuest = "guest"
	AboutOther = "other"
)

type Snapshot struct {
	Version string  `json:"version"`
	Summary string  `json:"summary"`
	Nodes   []Node  `json:"nodes"`
	Guests  []Guest `json:"guests"`
	Stores  []Store `json:"stores"`
	UPS     []UPS   `json:"ups"`
	Links   []Link  `json:"links,omitempty"`
	Issues  []Issue `json:"issues"`
	// Notes say what the system can't tell, so that silence never passes for good health.
	Notes []string `json:"notes,omitempty"`
	Array *Array   `json:"array,omitempty"`

	Supplies []Supply `json:"supplies,omitempty"` // printers only
}

// Report adds an issue. Its key is made of the format and the names in it, not
// the numbers, so "Disk sda is at 51 °C" and "... 52 °C" are the same issue.
func (s *Snapshot) Report(about, level, f string, a ...any) {
	key := []string{f}
	for _, x := range a {
		if t, ok := x.(string); ok {
			key = append(key, t)
		}
	}
	s.Issues = append(s.Issues, Issue{Level: level, Text: fmt.Sprintf(f, a...), About: about, Key: strings.Join(key, "|")})
}

func (s *Snapshot) Warn(f string, a ...any) { s.Report(AboutOther, "warn", f, a...) }
func (s *Snapshot) Bad(f string, a ...any)  { s.Report(AboutOther, "bad", f, a...) }

// Full adds an issue when a filesystem is nearly full.
func (s *Snapshot) Full(name string, used, total float64) {
	if total <= 0 {
		return
	}
	level := "warn"
	p := used / total * 100
	if p < 90 {
		return
	} else if p >= 95 {
		level = "bad"
	}
	s.Report(AboutSpace, level, "%s is %.0f%% full", name, p)
}

// Hot adds an issue when something is too hot, and returns its level or "".
func (s *Snapshot) Hot(name string, temp, warn, bad int) string {
	level := "warn"
	if temp < warn {
		return ""
	} else if temp >= bad {
		level = "bad"
	}
	s.Report(AboutTemp, level, "%s is at %d °C", name, temp)
	return level
}

// The processor's limits. Many run hot for a moment, so these are high.
const cpuWarm, cpuHot = 85, 95

var (
	ErrTooPowerful = errors.New("this credential can change things")
	ErrUnverified  = errors.New("the system didn't say what this credential may do")
	ErrAuth        = errors.New("the system refused the credential")
)

// Client talks to one system. It never follows redirects, because they could
// carry the credential to another address.
type Client struct {
	Base   string
	Secret func(name string) (string, error)
	HTTP   *http.Client

	// session is a sign-in that a plugin keeps between requests. A client is
	// used by one goroutine at a time.
	session string
}

const maxBody = 16 << 20

// StatusError is an answer that says the request failed.
type StatusError struct {
	Code int
	Body []byte
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("the system answered with an error (HTTP %d)", e.Code)
}

// Do sends a request and returns the body of a 200 or 202 answer.
func (c *Client) Do(ctx context.Context, method, path string, h http.Header, body io.Reader) ([]byte, error) {
	r, err := http.NewRequestWithContext(ctx, method, c.Base+path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range h {
		r.Header[k] = v
	}
	res, err := c.HTTP.Do(r)
	if err != nil {
		return nil, Explain(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return nil, Explain(err)
	}
	if len(b) > maxBody {
		return nil, errors.New("the answer was too large")
	}
	switch {
	case res.StatusCode == 401 || res.StatusCode == 403:
		return nil, ErrAuth
	case res.StatusCode >= 300 && res.StatusCode < 400:
		return nil, fmt.Errorf("the system redirects to %s: use that address instead", origin(res.Header.Get("Location")))
	case res.StatusCode != 200 && res.StatusCode != 202:
		return nil, &StatusError{res.StatusCode, b}
	}
	return b, nil
}

func origin(s string) string {
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		return u.Scheme + "://" + u.Host
	}
	return "another page"
}

// Explain turns common network errors into plain words.
func Explain(err error) error {
	var pin *PinError
	var dns *net.DNSError
	switch {
	case errors.As(err, &pin):
		return pin
	case errors.As(err, &dns):
		return fmt.Errorf("the name %s can't be found", dns.Name)
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return errors.New("no answer in time")
	case strings.Contains(err.Error(), "connection refused"):
		return errors.New("connection refused: the machine is up, but nothing is listening at this address")
	case strings.Contains(err.Error(), "no route to host"):
		return errors.New("the machine can't be reached")
	case errors.Is(err, io.EOF) || strings.Contains(err.Error(), "connection reset"):
		return errors.New("the connection was cut off")
	case strings.Contains(err.Error(), "server gave HTTP response to HTTPS client"):
		return errors.New("this address speaks http, not https")
	}
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}

func isTimeout(err error) bool {
	var n net.Error
	return errors.As(err, &n) && n.Timeout()
}

const Timeout = 20 * time.Second

// count sums up the guests of one kind, such as "3 of 5 apps running, 1 with a problem".
func (s *Snapshot) count(kind, word string) string {
	all, run, bad := 0, 0, 0
	for _, g := range s.Guests {
		if g.Kind != kind {
			continue
		}
		all++
		switch g.State {
		case "running":
			run++
		case "problem":
			bad++
		}
	}
	t := fmt.Sprintf("%d of %d %s running", run, all, word)
	if bad > 0 {
		t += fmt.Sprintf(", %d with a problem", bad)
	}
	return t
}
