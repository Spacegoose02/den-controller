package systems

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Spacegoose02/den-controller/internal/plugin"
	"github.com/Spacegoose02/den-controller/internal/vault"
)

// Job is an action that is running, or that failed a short while ago.
type Job struct {
	Guest  string `json:"guest"` // its ID
	Name   string `json:"name"`
	Action string `json:"action"`
	Error  string `json:"error,omitempty"`
	// Waiting is set while another update on the same system goes first.
	Waiting bool `json:"waiting,omitempty"`
	ended   time.Time
}

// Times are variables so that tests don't have to wait.
var (
	actFor     = 5 * time.Minute  // the longest an action may take
	installFor = 25 * time.Minute // images can be large
	settleFor  = 90 * time.Second // then how long the new state may take to show
	settleGap  = 3 * time.Second
	keepError  = 10 * time.Minute
)

// SetControl stores the credential that may start and stop this system's
// guests, once it has proved that it can't do much more than that.
func (m *Manager) SetControl(ctx context.Context, id string, secrets map[string]string) error {
	s, err := m.Get(id)
	if err != nil {
		return err
	}
	k, _ := kind(s.Kind)
	if k.Control == nil {
		return InputError{errors.New("the controller can't control this type of system")}
	}
	if err := m.vault.Ready(); err != nil {
		return err
	}
	if secrets, err = clean(k.Control.Fields, secrets); err != nil {
		return err
	}
	c := client(s.URL, s.pin, secrets)
	defer c.HTTP.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if err := k.Control.Check(ctx, c); err != nil {
		return InputError{err}
	}
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// It was checked against this address, so it is stored only for this address.
	var now string
	if err := tx.QueryRow(`SELECT url FROM systems WHERE id=?`, id).Scan(&now); err != nil || now != s.URL {
		return InputError{errors.New("the system changed in the meantime: try again")}
	}
	for _, f := range k.Control.Fields {
		if err := m.vault.Put(tx, id, vault.Locked, f.Name, secrets[f.Name]); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DropControl forgets the control credential. It works with a locked vault.
func (m *Manager) DropControl(id string) error {
	res, err := m.db.Exec(`DELETE FROM credentials WHERE system_id=? AND grp='locked'`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Act starts an action on a guest in the background. done gets the result.
func (m *Manager) Act(id, guest, action string, done func(error)) (System, plugin.Guest, error) {
	s, g, err := m.Can(id, guest, action)
	if err != nil {
		return s, g, err
	}
	// Read the credential now, because the vault may lock while the action runs.
	_, k, c, err := m.Open(id, vault.Locked)
	if err != nil {
		return s, g, err
	}
	return s, g, m.launch(k, s, c, g, action, done)
}

// Can finds a guest, if the latest snapshot offers this action for it. It
// doesn't need the vault.
func (m *Manager) Can(id, guest, action string) (System, plugin.Guest, error) {
	var g plugin.Guest
	s, err := m.Get(id)
	if err != nil {
		return s, g, err
	}
	if !s.Control {
		return s, g, InputError{errors.New("turn on controls for this system first")}
	}
	if s.Status.Data == nil || slices.Contains([]string{"down", "auth", "cert"}, s.Status.State) {
		return s, g, InputError{errors.New("the controller can't see this system right now")}
	}
	// Only what the system itself listed, in a state where it makes sense.
	at := slices.IndexFunc(s.Status.Data.Guests, func(x plugin.Guest) bool { return x.ID == guest })
	if action == plugin.Install && !m.installable(s, guest) {
		return s, g, InputError{errors.New("there is no update to install here any more")}
	}
	if at < 0 {
		return s, g, InputError{errors.New("this isn't on the system any more")}
	}
	if g = s.Status.Data.Guests[at]; action != plugin.Install && !slices.Contains(g.Actions, action) {
		return s, g, InputError{fmt.Errorf("%s can't do that right now", g.Name)}
	}
	return s, g, nil
}

// launch runs an action in the background, one at a time for each guest.
func (m *Manager) launch(k plugin.Kind, s System, c *plugin.Client, g plugin.Guest, action string, done func(error)) error {
	id, guest := s.ID, g.ID
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.root.Err() != nil {
		return InputError{errors.New("the controller is shutting down")}
	}
	if j := m.jobs[id][guest]; j != nil && j.ended.IsZero() {
		return InputError{fmt.Errorf("%s is still busy with the last action", g.Name)}
	}
	if m.jobs[id] == nil {
		m.jobs[id] = map[string]*Job{}
	}
	j := &Job{Guest: guest, Name: g.Name, Action: action, Waiting: action == plugin.Install}
	m.jobs[id][guest] = j
	m.wait.Add(1)
	go func() {
		defer m.wait.Done()
		var err error
		if action == plugin.Install {
			err = m.install(k, s, c, g, j)
		} else {
			err = m.act(k, s, c, g, action)
		}
		done(err)
		m.mu.Lock()
		defer m.mu.Unlock()
		j.ended = time.Now()
		r := m.live[id]
		if action == plugin.Install && r != nil {
			r.askUpdates()
		}
		if err != nil {
			j.Error = err.Error()
			return
		}
		if action == plugin.Install && r != nil {
			// Built anew, because a reader may hold the old list.
			var left []plugin.Update
			for _, u := range r.updates.Items {
				if u.ID != guest {
					left = append(left, u)
				}
			}
			r.updates.Items = left
		}
		if m.jobs[id][guest] == j {
			delete(m.jobs[id], guest)
		}
	}()
	return nil
}

// installable reports whether the last look for updates found one for this
// guest that can be installed from here.
func (m *Manager) installable(s System, guest string) bool {
	k, _ := kind(s.Kind)
	m.mu.RLock()
	defer m.mu.RUnlock()
	r := m.live[s.ID]
	return r != nil && slices.ContainsFunc(r.updates.Items, func(u plugin.Update) bool { return u.ID == guest && k.Control.CanInstall(u) })
}

// install updates one guest. Updates on the same system take turns, because
// each one downloads a lot and may restart something the next one needs.
func (m *Manager) install(k plugin.Kind, s System, c *plugin.Client, g plugin.Guest, j *Job) error {
	m.mu.Lock()
	turn := m.turns[s.ID]
	if turn == nil {
		turn = make(chan struct{}, 1)
		m.turns[s.ID] = turn
	}
	m.mu.Unlock()
	select {
	case turn <- struct{}{}:
	case <-m.root.Done():
		return errors.New("the controller was stopped before this update began")
	}
	defer func() { <-turn }()
	m.mu.Lock()
	j.Waiting = false
	m.mu.Unlock()
	return m.do(s, c, g, plugin.Install, installFor, func(ctx context.Context) error { return k.Control.Install(ctx, c, g.ID) })
}

func (m *Manager) act(k plugin.Kind, s System, c *plugin.Client, g plugin.Guest, action string) error {
	return m.do(s, c, g, action, actFor, func(ctx context.Context) error { return k.Control.Act(ctx, c, g.ID, action) })
}

// do runs an action, then waits until the guest's state shows the result.
func (m *Manager) do(s System, c *plugin.Client, g plugin.Guest, action string, limit time.Duration, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(m.root, limit)
	defer cancel()
	c.HTTP.Timeout = limit
	defer c.HTTP.CloseIdleConnections()
	err := f(ctx)
	switch {
	case m.root.Err() != nil:
		return errors.New("the controller was stopped before it heard the result")
	case errors.Is(err, plugin.ErrAuth):
		return errors.New("the system refused the control credential: it may have expired")
	case err != nil:
		return err
	case action == plugin.Identify: // it changes no state
		return nil
	}
	if action == plugin.Install && g.State == "stopped" {
		_ = m.Refresh(s.ID)
		return nil // it stays stopped, as it was
	}
	// Many systems answer before the guest has really stopped or started, so
	// look until its state shows it.
	for end := time.Now().Add(settleFor); time.Now().Before(end); {
		switch state, seen := m.look(s.ID, g, action); {
		case !seen:
		case state == "" && action == plugin.Install: // not back yet
		case state == "": // it is gone, for example a container that removes itself
			return nil
		case action == plugin.Cancel: // it is done once the job is gone
		case action == plugin.Stop && state == "stopped", action != plugin.Stop && state != "stopped":
			return nil
		}
		select {
		case <-m.root.Done():
			return errors.New("the controller was stopped before it saw the result")
		case <-time.After(settleGap):
		}
	}
	if action == plugin.Cancel {
		return errors.New("the printer accepted this, but the job is still in its queue")
	}
	if action == plugin.Stop {
		return errors.New("the system accepted this, but it hasn't stopped yet")
	}
	if action == plugin.Install {
		return errors.New("the new version is installed, but it isn't running")
	}
	return errors.New("the system accepted this, but it isn't running")
}

// look checks the system again and returns the guest's new state. seen is
// false when there was no fresh answer.
func (m *Manager) look(id string, want plugin.Guest, action string) (state string, seen bool) {
	st, ok := m.fresh(id)
	if !ok {
		return "", false
	}
	for _, g := range st.Data.Guests {
		// An updated container has a new ID.
		if g.ID == want.ID || action == plugin.Install && g.Kind == want.Kind && g.Name == want.Name {
			return g.State, true
		}
	}
	return "", true
}

// fresh checks the system again and waits for the answer. ok is false when it
// didn't give one.
func (m *Manager) fresh(id string) (st Status, ok bool) {
	m.mu.RLock()
	r := m.live[id]
	var need int
	if r != nil {
		need = r.begun + 1
	}
	m.mu.RUnlock()
	if r == nil || m.Refresh(id) != nil {
		return st, false
	}
	for range 200 {
		m.mu.RLock()
		ended, st := r.ended, r.status
		m.mu.RUnlock()
		if ended >= need {
			return st, st.GoodAt == st.CheckedAt && st.Data != nil
		}
		select {
		case <-m.root.Done():
			return st, false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return st, false
}

// jobsOf lists running actions and recent failures. The caller holds m.mu.
func (m *Manager) jobsOf(id string) []Job {
	var out []Job
	for _, j := range m.jobs[id] {
		if j.ended.IsZero() || time.Since(j.ended) < keepError {
			out = append(out, *j)
		}
	}
	slices.SortFunc(out, func(a, b Job) int { return strings.Compare(a.Guest, b.Guest) })
	return out
}

// Wait returns when every action has recorded its result. Call it after the
// context given to New has ended.
func (m *Manager) Wait() {
	m.mu.Lock() // lets an Act that has already begun count itself
	m.mu.Unlock()
	m.wait.Wait()
}
