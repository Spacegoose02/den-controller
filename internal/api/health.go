package api

import (
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Spacegoose02/den-controller/internal/health"
	"github.com/Spacegoose02/den-controller/internal/systems"
)

// history, alerts and what reaches the phone.
func init() {
	feature(func(s *Server, h route) {
		m := health.New(s.DB, s.Vault, s.Systems, s.Origin)
		s.Health = m
		m.Start(s.Ctx)
		x := healthAPI{s, m}
		h("GET /api/health/history/{id}", member, x.history)
		h("GET /api/health/alerts", member, x.alerts)
		h("GET /api/health/alerts/past", member, x.past)
		h("POST /api/health/alerts/{id}/snooze", member, x.snooze)
		h("POST /api/health/mute/{id}", member, x.mute)
		h("GET /api/health/notify", member, x.notify)
		h("PUT /api/health/notify", confirmed, x.save)
		h("POST /api/health/notify/test", confirmed, x.test)
		h("POST /api/health/devices", confirmed, x.addDevice)
		h("DELETE /api/health/devices/{id}", confirmed, x.removeDevice)
	})
}

type healthAPI struct {
	s *Server
	m *health.Monitor
}

func (x healthAPI) history(_ http.ResponseWriter, r *http.Request) (any, error) {
	rng := r.URL.Query().Get("range")
	if _, ok := health.Ranges[rng]; !ok {
		return nil, fail(422, "input", "choose a day, a week, a month or a year")
	}
	sys, err := x.s.Systems.Get(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return x.m.History(sys.ID, rng)
}

func (x healthAPI) alerts(http.ResponseWriter, *http.Request) (any, error) {
	open, err := x.m.Open()
	if err != nil {
		return nil, err
	}
	mutes, err := x.m.Mutes()
	return map[string]any{"open": open, "mutes": mutes}, err
}

func (x healthAPI) past(_ http.ResponseWriter, r *http.Request) (any, error) {
	before, _ := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	return x.m.Past(before, 50)
}

// hours reads how long to keep quiet: 0 to stop, at most 30 days.
func hours(r *http.Request) (time.Duration, error) {
	var in struct{ Hours int }
	if err := read(r, &in); err != nil {
		return 0, err
	}
	if in.Hours < 0 || in.Hours > 30*24 {
		return 0, fail(422, "input", "choose up to 30 days")
	}
	return time.Duration(in.Hours) * time.Hour, nil
}

func (x healthAPI) snooze(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	d, err := hours(r)
	if err != nil {
		return nil, err
	}
	a, err := x.m.Snooze(id, d)
	if errors.Is(err, health.ErrNoAlert) {
		return nil, fail(404, "not_found", err.Error())
	}
	if err == nil {
		x.s.note(r, "", quiet("Snooze alert", "Stop snoozing alert", d), a.System, nil, a.Text+length(d))
	}
	return nil, err
}

func (x healthAPI) mute(_ http.ResponseWriter, r *http.Request) (any, error) {
	d, err := hours(r)
	if err != nil {
		return nil, err
	}
	sys, err := x.s.Systems.Get(r.PathValue("id"))
	if err != nil {
		return nil, err
	}
	err = x.m.Mute(sys.ID, d)
	x.s.note(r, "", quiet("Mute alerts", "Unmute alerts", d), sys.Name, err, length(d))
	return nil, err
}

func quiet(on, off string, d time.Duration) string {
	if d == 0 {
		return off
	}
	return on
}

func length(d time.Duration) string {
	if d == 0 {
		return ""
	}
	return " for " + strconv.Itoa(int(d.Hours())) + " h"
}

func (x healthAPI) notify(http.ResponseWriter, *http.Request) (any, error) { return x.m.View() }

func (x healthAPI) save(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in health.Input
	if err := read(r, &in); err != nil {
		return nil, err
	}
	err := x.m.Save(in)
	x.s.note(r, "", "Change notifications", "", err, "")
	if err != nil {
		return nil, err
	}
	return x.m.View()
}

func (x healthAPI) test(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := x.m.Test(r.Context()); err != nil {
		return nil, systems.InputError{Err: err}
	}
	return nil, nil
}

func (x healthAPI) addDevice(_ http.ResponseWriter, r *http.Request) (any, error) {
	var in struct {
		Name         string
		Subscription health.Subscription
	}
	if err := read(r, &in); err != nil {
		return nil, err
	}
	err := x.m.AddDevice(session(r).User.ID, in.Name, in.Subscription)
	x.s.note(r, "", "Turn on notifications", in.Name, err, "")
	return nil, err
}

func (x healthAPI) removeDevice(_ http.ResponseWriter, r *http.Request) (any, error) {
	id, err := pathID(r)
	if err != nil {
		return nil, err
	}
	name, err := x.m.RemoveDevice(id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fail(404, "not_found", "that device is already gone")
	}
	x.s.note(r, "", "Turn off notifications", name, err, "")
	return nil, err
}
