package plugin

import "context"

// Blocker describes how a kind of system keeps single devices off the network
// and lets them back in. A block has no timer, because undoing one is easy: as
// long as the controller itself is never blocked.
type Blocker struct {
	// List uses the read-only credential. It leaves out devices that can neither
	// be blocked nor let back in.
	List func(context.Context, *Client) ([]NetDevice, error)
	// Set uses the control credential, and makes sure that the change took
	// effect. id comes from a fresh List.
	Set func(ctx context.Context, c *Client, id string, blocked bool) error
}

// NetDevice is something that uses the network, such as a phone.
type NetDevice struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	IP      string `json:"ip,omitempty"`
	Network string `json:"network,omitempty"` // the Wi-Fi it uses now
	Site    string `json:"site,omitempty"`    // empty when there is only one
	Online  bool   `json:"online"`
	Seen    int64  `json:"seen,omitempty"`
	Blocked bool   `json:"blocked"`
	Fixed   string `json:"fixed,omitempty"` // why it can't be blocked
}

var blockKinds = map[string]Blocker{}

// BlockerOf returns how to block devices with a kind of system. ok is false for
// one that can't.
func BlockerOf(kind string) (b Blocker, ok bool) {
	b, ok = blockKinds[kind]
	return
}
