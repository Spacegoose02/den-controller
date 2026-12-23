package api

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// Looking uses the read-only credential, so it works while the vault is locked.
func init() {
	feature(func(s *Server, h route) {
		h("GET /api/systems/{id}/devices", member, func(_ http.ResponseWriter, r *http.Request) (any, error) {
			ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
			defer cancel()
			_, list, err := s.netDevices(ctx, r)
			return list, err
		})
		h("POST /api/systems/{id}/devices", confirmed, s.blockDevice)
	})
}

// netDevices lists what can be blocked, except what the owner needs to unblock
// it again.
func (s *Server) netDevices(ctx context.Context, r *http.Request) (plugin.Blocker, []plugin.NetDevice, error) {
	sys, _, c, err := s.Systems.Open(r.PathValue("id"), vault.Always)
	if err != nil {
		return plugin.Blocker{}, nil, err
	}
	defer c.HTTP.CloseIdleConnections()
	b, ok := plugin.BlockerOf(sys.Kind)
	if !ok {
		return b, nil, fail(422, "input", "the controller can't block devices with this kind of system")
	}
	list, err := b.List(ctx, c)
	if err != nil {
		return b, nil, fail(422, "input", err.Error())
	}
	visitor, own := address(s.clientIP(r)), s.addresses(ctx)
	for i, d := range list {
		ip := address(d.IP)
		switch {
		case !ip.IsValid() || d.Fixed != "":
		case ip == visitor:
			list[i].Fixed = "You are using it now"
		case slices.Contains(own, ip):
			list[i].Fixed = "Den Controller runs on it"
		}
	}
	return b, list, nil
}

func address(s string) netip.Addr {
	a, _ := netip.ParseAddr(s)
	return a.Unmap()
}

// addresses lists the controller's own, and the one that its name leads to. In
// a container only the second is the server's.
func (s *Server) addresses(ctx context.Context) (own []netip.Addr) {
	all, _ := net.InterfaceAddrs()
	for _, x := range all {
		if n, ok := x.(*net.IPNet); ok {
			own = append(own, address(n.IP.String()))
		}
	}
	if u, err := url.Parse(s.Origin); err == nil && u.Hostname() != "" {
		ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		named, _ := net.DefaultResolver.LookupNetIP(ctx, "ip", u.Hostname())
		for _, a := range named {
			own = append(own, a.Unmap())
		}
	}
	return own
}

func (s *Server) blockDevice(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		ID      string
		Blocked *bool
	}
	if err := read(r, &in); err != nil {
		return nil, err
	}
	if in.Blocked == nil {
		return nil, fail(422, "input", "choose whether to block it")
	}
	sys, _, c, err := s.Systems.Open(r.PathValue("id"), vault.Locked)
	if err != nil {
		return nil, err
	}
	defer c.HTTP.CloseIdleConnections()
	// Closing the page must not leave the result unknown.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 60*time.Second)
	defer cancel()
	b, list, err := s.netDevices(ctx, r)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(list, func(d plugin.NetDevice) bool { return d.ID == in.ID })
	if at < 0 {
		return nil, fail(422, "input", "this device isn't on the list any more")
	}
	d := &list[at]
	if d.Blocked == *in.Blocked {
		return list, nil // somebody else was faster
	}
	if *in.Blocked && d.Fixed != "" {
		return nil, fail(422, "input", d.Name+" can't be blocked. "+d.Fixed)
	}
	err = b.Set(ctx, c, d.ID, *in.Blocked)
	if errors.Is(err, plugin.ErrAuth) {
		err = errors.New("the control credential was refused: replace it under Controls")
	}
	action := "Unblock device"
	if *in.Blocked {
		action = "Block device"
	}
	s.note(r, "", action, sys.Name+": "+d.Name, err, "")
	if err != nil {
		return nil, fail(422, "input", err.Error())
	}
	d.Blocked = *in.Blocked
	return list, nil
}
