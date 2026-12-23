package api

import (
	"net/http"
	"strconv"

	"github.com/Spacegoose02/den-controller/internal/plugin"
)

func init() {
	feature(func(s *Server, h route) {
		h("GET /api/systems/{id}/logs", member, s.logSources)
		h("GET /api/systems/{id}/log", member, s.readLog)
	})
}

func (s *Server) logSources(_ http.ResponseWriter, r *http.Request) (any, error) {
	return s.Systems.LogSources(r.Context(), r.PathValue("id"), r.URL.Query().Get("guest"))
}

func (s *Server) readLog(_ http.ResponseWriter, r *http.Request) (any, error) {
	v := r.URL.Query()
	q := plugin.LogQuery{Source: v.Get("source"), Level: v.Get("level"), Text: v.Get("text"), Lines: 200}
	if x := v.Get("lines"); x != "" {
		n, err := strconv.Atoi(x)
		if err != nil || n < 1 || n > plugin.MaxLogLines {
			return nil, fail(422, "input", "choose between 1 and 2000 lines")
		}
		q.Lines = n
	}
	if q.Level != "" && q.Level != plugin.LogWarn && q.Level != plugin.LogError {
		return nil, fail(422, "input", "choose all lines, warnings or errors")
	}
	if len(q.Text) > 200 {
		return nil, fail(422, "input", "the search text is too long")
	}
	return s.Systems.ReadLog(r.Context(), r.PathValue("id"), q)
}
