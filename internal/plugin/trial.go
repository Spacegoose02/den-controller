package plugin

import "context"

// Tries describes how a kind of system makes a change that could cut the
// controller off. The system itself takes the change back, unless somebody
// keeps it in time. S is what can be changed and X is a change. All of it uses
// the control credential.
type Tries[S Tried, X Change[S]] struct {
	Read func(context.Context, *Client) (S, error)
	// Try makes a change and leaves it open for TrySeconds. It was already
	// checked against a fresh Read. On an error, nothing is left open that the
	// system doesn't take back.
	Try func(context.Context, *Client, X) error
	// Keep and Undo settle the open change with this ID. Undo returns before
	// the old settings are back.
	Keep func(ctx context.Context, c *Client, id string) error
	Undo func(ctx context.Context, c *Client, id string) error
}

// TrySeconds is how long a change waits for somebody to keep it.
const TrySeconds = 90

// Tried is a state that holds a Trial.
type Tried interface{ Waiting() *Trial }

// Change is something to try on a system with the state S.
type Change[S Tried] interface {
	Prepare(S) error // checks it against what the system shows now
	Done(S) bool     // whether the system shows it
	Say() string     // for the activity log, or empty when there is nothing to say
}

// Trial is the part of a state that is about the change that waits.
type Trial struct {
	Ready bool        `json:"ready"` // whether a change could be taken back
	Open  *OpenChange `json:"open"`  // the change that waits, if any
	Last  *LastChange `json:"last"`  // how the change before it ended
}

func (t *Trial) Waiting() *Trial { return t }

type OpenChange struct {
	ID   string `json:"id"`
	Left int    `json:"left"` // seconds
	Text string `json:"text"` // empty when the controller doesn't know
}

type LastChange struct {
	ID     string `json:"id"`
	Result string `json:"result"` // kept, undone, expired, restarted or damaged
	At     int64  `json:"at"`
	Text   string `json:"text"`
}
