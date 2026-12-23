package api

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/Spacegoose02/den-controller/internal/db"
)

// The owner's arrangement of the cards on the Systems page. Without one, the
// web app arranges them itself.
func init() {
	db.Add("board", `CREATE TABLE board (
		user_id INTEGER PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
		layout TEXT NOT NULL
	)`)
	feature(func(s *Server, h route) {
		h("GET /api/board", member, s.board)
		h("PUT /api/board", member, s.saveBoard)
		h("DELETE /api/board", member, s.resetBoard)
	})
}

type boardCard struct {
	ID string `json:"id"`
	W  int    `json:"w"` // of 12 columns
	H  int    `json:"h"` // rows
}

type boardLayout struct {
	Cards  []boardCard `json:"cards"`
	Hidden []string    `json:"hidden"`
}

func (l boardLayout) check() error {
	if len(l.Cards)+len(l.Hidden) > 500 {
		return fail(422, "input", "that is too many cards")
	}
	seen := map[string]bool{}
	one := func(id string) error {
		if id == "" || len(id) > 100 || seen[id] {
			return fail(422, "input", "a card is listed twice or has no usable name")
		}
		seen[id] = true
		return nil
	}
	for _, c := range l.Cards {
		if err := one(c.ID); err != nil {
			return err
		}
		if c.W < 3 || c.W > 12 || c.H < 2 || c.H > 8 {
			return fail(422, "input", "a card is too small or too large")
		}
	}
	for _, id := range l.Hidden {
		if err := one(id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) board(_ http.ResponseWriter, r *http.Request) (any, error) {
	var raw string
	err := s.DB.QueryRow(`SELECT layout FROM board WHERE user_id=?`, session(r).User.ID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return map[string]any{"layout": nil}, nil
	}
	return map[string]any{"layout": json.RawMessage(raw)}, err
}

func (s *Server) saveBoard(_ http.ResponseWriter, r *http.Request) (any, error) {
	l := boardLayout{Cards: []boardCard{}, Hidden: []string{}}
	if err := read(r, &l); err != nil {
		return nil, err
	}
	if err := l.check(); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(l)
	if err == nil {
		_, err = s.DB.Exec(`INSERT INTO board (user_id, layout) VALUES (?,?) ON CONFLICT DO UPDATE SET layout=excluded.layout`, session(r).User.ID, string(raw))
	}
	s.note(r, "", "Arranged the Systems page", "", err, "")
	return nil, err
}

func (s *Server) resetBoard(_ http.ResponseWriter, r *http.Request) (any, error) {
	_, err := s.DB.Exec(`DELETE FROM board WHERE user_id=?`, session(r).User.ID)
	s.note(r, "", "Reset the Systems page's arrangement", "", err, "")
	return nil, err
}
