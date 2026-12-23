package api

import (
	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/trial"
)

func init() {
	feature(func(s *Server, h route) {
		trials(s, h, "firewall", &trial.Manager[*plugin.FirewallState, *plugin.FirewallChange]{
			Systems: s.Systems, Of: plugin.FirewallOf, Word: "firewall",
		}, func() *plugin.FirewallChange { return new(plugin.FirewallChange) })
	})
}
