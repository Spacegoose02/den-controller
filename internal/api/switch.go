package api

import (
	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/trial"
)

func init() {
	feature(func(s *Server, h route) {
		trials(s, h, "switch", &trial.Manager[*plugin.SwitchState, *plugin.SwitchChange]{
			Systems: s.Systems, Of: plugin.SwitchOf, Word: "device",
		}, func() *plugin.SwitchChange { return new(plugin.SwitchChange) })
	})
}
