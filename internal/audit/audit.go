// Package audit keeps the record of who did what. Each entry's hash covers the
// one before it, so an edited or removed entry shows up in Verify.
package audit

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"sync"
	"time"
)

type Entry struct {
	ID     int64  `json:"id"`
	At     int64  `json:"at"`
	Actor  string `json:"actor"`
	IP     string `json:"ip"`
	Action string `json:"action"`
	Target string `json:"target"`
	Result string `json:"result"`
	Detail string `json:"detail"`
}

type Log struct {
	db   *sql.DB
	mu   sync.Mutex
	copy chan []byte
}

// New starts the log. forward is "", or udp://host:port or tcp://host:port of a
// syslog server that gets a copy of every entry.
func New(db *sql.DB, forward string) (*Log, error) {
	l := &Log{db: db}
	if forward == "" {
		return l, nil
	}
	u, err := url.Parse(forward)
	if err != nil || (u.Scheme != "udp" && u.Scheme != "tcp") || u.Port() == "" {
		return nil, fmt.Errorf("audit copy address %q should look like udp://192.168.1.10:514", forward)
	}
	l.copy = make(chan []byte, 256)
	go l.send(u.Scheme, u.Host)
	return l, nil
}

func hash(prev []byte, e Entry) []byte {
	e.ID = 0
	b, _ := json.Marshal(e)
	h := sha256.New()
	h.Write(prev)
	h.Write(b)
	return h.Sum(nil)
}

// Add records an entry. Never pass a secret in detail.
func (l *Log) Add(e Entry) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e.At == 0 {
		e.At = time.Now().Unix()
	}
	var prev []byte
	if err := l.db.QueryRow(`SELECT hash FROM audit ORDER BY id DESC LIMIT 1`).Scan(&prev); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	res, err := l.db.Exec(`INSERT INTO audit (at,actor,ip,action,target,result,detail,hash) VALUES (?,?,?,?,?,?,?,?)`,
		e.At, e.Actor, e.IP, e.Action, e.Target, e.Result, e.Detail, hash(prev, e))
	if err != nil {
		return err
	}
	e.ID, _ = res.LastInsertId()
	b, _ := json.Marshal(e)
	log.Printf("audit %s", b)
	if l.copy != nil {
		select {
		case l.copy <- b:
		default:
			log.Print("audit: the copy server is not keeping up, an entry was kept only here")
		}
	}
	return nil
}

// List returns up to n entries older than before (0 means the newest).
func (l *Log) List(before int64, n int) ([]Entry, error) {
	if before <= 0 {
		before = 1 << 62
	}
	rows, err := l.db.Query(`SELECT id,at,actor,ip,action,target,result,detail FROM audit WHERE id<? ORDER BY id DESC LIMIT ?`, before, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		if err := rows.Scan(&e.ID, &e.At, &e.Actor, &e.IP, &e.Action, &e.Target, &e.Result, &e.Detail); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// Verify walks the chain and returns the first entry that doesn't fit, or 0.
func (l *Log) Verify() (int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rows, err := l.db.Query(`SELECT id,at,actor,ip,action,target,result,detail,hash FROM audit ORDER BY id`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	var prev []byte
	for rows.Next() {
		var e Entry
		var h []byte
		if err := rows.Scan(&e.ID, &e.At, &e.Actor, &e.IP, &e.Action, &e.Target, &e.Result, &e.Detail, &h); err != nil {
			return 0, err
		}
		if !bytes.Equal(h, hash(prev, e)) {
			return e.ID, nil
		}
		prev = h
	}
	return 0, rows.Err()
}

func (l *Log) send(network, addr string) {
	host, _ := os.Hostname()
	var c net.Conn
	for b := range l.copy {
		// facility 13 (log audit), severity 6 (informational)
		line := fmt.Sprintf("<110>1 %s %s den-controller - - - %s\n", time.Now().UTC().Format(time.RFC3339), host, b)
		for try := 0; try < 2; try++ {
			if c == nil {
				var err error
				if c, err = net.DialTimeout(network, addr, 5*time.Second); err != nil {
					c = nil
					log.Printf("audit: can't reach the copy server: %v", err)
					break
				}
			}
			c.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := c.Write([]byte(line)); err == nil {
				break
			}
			c.Close()
			c = nil
		}
	}
}
