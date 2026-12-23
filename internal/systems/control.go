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
	Action string `json:"action"`
	Error  string `json:"error,omitempty"`
	ended  time.Time
}

// Times are variables so that tests don't have to wait.
var (
	actFor    = 5 * time.Minute  // the longest an action may take
	settleFor = 90 * time.Second // then how long the new state may take to show
	settleGap = 3 * time.Second
	keepError = 10 * time.Minute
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

// ControlCan says what a system's control credential is used for.
func ControlCan(id string) string {
	if k, _ := kind(id); k.Control != nil && k.Control.Can != "" {
		return k.Control.Can
	}
	return "start, stop and restart"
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
	var g plugin.Guest
	s, err := m.Get(id)
	if err != nil {
		return s, g, err
	}
	k, _ := kind(s.Kind)
	if k.Control == nil || !s.Control {
		return s, g, InputError{errors.New("turn on controls for this system first")}
	}
	if s.Status.Data == nil || slices.Contains([]string{"down", "auth", "cert"}, s.Status.State) {
		return s, g, InputError{errors.New("the controller can't see this system right now")}
	}
	// Only what the system itself listed, in a state where it makes sense.
	at := slices.IndexFunc(s.Status.Data.Guests, func(x plugin.Guest) bool { return x.ID == guest })
	if at < 0 {
		return s, g, InputError{errors.New("this isn't on the system any more")}
	}
	if g = s.Status.Data.Guests[at]; !slices.Contains(g.Actions, action) {
		return s, g, InputError{fmt.Errorf("%s can't do that right now", g.Name)}
	}
	// Read the credential now, because the vault may lock while the action runs.
	if err := m.vault.Ready(); err != nil {
		return s, g, err
	}
	secrets := map[string]string{}
	for _, f := range k.Control.Fields {
		if secrets[f.Name], err = m.vault.Get(id, vault.Locked, f.Name); err != nil {
			return s, g, err
		}
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.root.Err() != nil {
		return s, g, InputError{errors.New("the controller is shutting down")}
	}
	if j := m.jobs[id][guest]; j != nil && j.ended.IsZero() {
		return s, g, InputError{fmt.Errorf("%s is still busy with the last action", g.Name)}
	}
	if m.jobs[id] == nil {
		m.jobs[id] = map[string]*Job{}
	}
	j := &Job{Guest: guest, Action: action}
	m.jobs[id][guest] = j
	m.wait.Add(1)
	go func() {
		defer m.wait.Done()
		err := m.act(k, s, secrets, guest, action)
		done(err)
		m.mu.Lock()
		defer m.mu.Unlock()
		j.ended = time.Now()
		if err != nil {
			j.Error = err.Error()
		} else if m.jobs[id][guest] == j {
			delete(m.jobs[id], guest)
		}
	}()
	return s, g, nil
}

func (m *Manager) act(k plugin.Kind, s System, secrets map[string]string, guest, action string) error {
	ctx, cancel := context.WithTimeout(m.root, actFor)
	defer cancel()
	c := client(s.URL, s.pin, secrets)
	c.HTTP.Timeout = actFor
	defer c.HTTP.CloseIdleConnections()
	err := k.Control.Act(ctx, c, guest, action)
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
	// Many systems answer before the guest has really stopped or started, so
	// look until its state shows it.
	for end := time.Now().Add(settleFor); time.Now().Before(end); {
		switch state, seen := m.look(s.ID, guest); {
		case !seen:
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
	return errors.New("the system accepted this, but it isn't running")
}

// look checks the system again and returns the guest's new state. seen is
// false when there was no fresh answer.
func (m *Manager) look(id, guest string) (state string, seen bool) {
	m.mu.RLock()
	r := m.live[id]
	var need int
	if r != nil {
		need = r.begun + 1
	}
	m.mu.RUnlock()
	if r == nil || m.Refresh(id) != nil {
		return "", false
	}
	for range 200 {
		m.mu.RLock()
		ended, st := r.ended, r.status
		m.mu.RUnlock()
		if ended >= need {
			if st.GoodAt != st.CheckedAt || st.Data == nil {
				return "", false
			}
			for _, g := range st.Data.Guests {
				if g.ID == guest {
					return g.State, true
				}
			}
			return "", true
		}
		select {
		case <-m.root.Done():
			return "", false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return "", false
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
