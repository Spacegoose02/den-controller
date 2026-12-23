package api

import "testing"

func TestBoard(t *testing.T) {
	r := newRig(t)
	r.ready()
	if out := r.want(200, "GET", "/api/board", nil); out["layout"] != nil {
		t.Fatalf("%v", out)
	}
	card := func(id string, w, h int) map[string]any { return map[string]any{"id": id, "w": w, "h": h} }
	save := func(want int, hidden []string, cards ...map[string]any) {
		t.Helper()
		r.want(want, "PUT", "/api/board", map[string]any{"cards": cards, "hidden": hidden})
	}
	save(200, []string{"updates"}, card("needs", 5, 4), card("sys:a", 3, 2))
	save(422, nil, card("needs", 2, 4))
	save(422, nil, card("needs", 5, 9))
	save(422, []string{"needs"}, card("needs", 5, 4))
	save(422, nil, card("", 5, 4))
	r.want(400, "PUT", "/api/board", map[string]any{"cards": "x"})

	l := r.want(200, "GET", "/api/board", nil)["layout"].(map[string]any)
	if c := l["cards"].([]any); len(c) != 2 || c[0].(map[string]any)["id"] != "needs" || l["hidden"].([]any)[0] != "updates" {
		t.Errorf("%v", l)
	}
	r.want(200, "DELETE", "/api/board", nil)
	if out := r.want(200, "GET", "/api/board", nil); out["layout"] != nil {
		t.Errorf("%v", out)
	}
}
