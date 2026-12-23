package patch

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // the image has no time zones of its own
)

const (
	scheduleKey = "patch.schedule"
	scheduler   = "schedule" // the actor of a run that began by itself
	// late is how long after its time a run may still begin. After that it
	// waits for the next day, so that nothing restarts at noon.
	late       = 2 * time.Hour
	checkEvery = 6 * time.Hour
)

// Schedule says when each group is installed. Groups are apart on purpose:
// one can be on while the others are off.
type Schedule struct {
	Zone   string            `json:"zone"` // such as Europe/Paris
	Groups map[string]Timing `json:"groups"`
}

type Timing struct {
	On   bool   `json:"on"`
	Days []int  `json:"days"` // 0 is Sunday
	Time string `json:"time"` // 24 hours, such as 03:30
	// Restart allows restarting a server whose update needs it.
	Restart bool `json:"restart"`
	// Skip names what to leave alone: a server's ID, or system|name for a
	// container, whose own ID changes with each update.
	Skip []string `json:"skip"`

	Last int64 `json:"last"` // the latest time that was dealt with
	// Due is set while Docker updates wait for the vault.
	Due int64 `json:"due,omitempty"`
}

func (m *Manager) Schedule() (Schedule, error) {
	s := Schedule{Zone: "UTC", Groups: map[string]Timing{}}
	var raw []byte
	err := m.db.QueryRow(`SELECT value FROM settings WHERE key=?`, scheduleKey).Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &s)
	} else if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	for g, t := range map[string]string{Security: "03:00", System: "03:30", Docker: "04:30"} {
		if _, ok := s.Groups[g]; !ok {
			days := []int{0}
			if g == Security {
				days = []int{0, 1, 2, 3, 4, 5, 6}
			}
			s.Groups[g] = Timing{Days: days, Time: t, Skip: []string{}}
		}
	}
	return s, err
}

func (m *Manager) store(s Schedule) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	_, err = m.db.Exec(`INSERT INTO settings (key,value) VALUES (?,?) ON CONFLICT DO UPDATE SET value=excluded.value`, scheduleKey, raw)
	return err
}

// SetTiming changes when one group is installed.
func (m *Manager) SetTiming(group, zone string, t Timing) error {
	if !slices.Contains(groups, group) {
		return bad("choose a group")
	}
	if _, err := time.LoadLocation(zone); err != nil || zone == "" || zone == "Local" {
		return bad("the browser's time zone isn't known here")
	}
	if _, err := time.Parse("15:04", t.Time); err != nil || len(t.Time) != 5 {
		return bad("enter a time such as 03:30")
	}
	slices.Sort(t.Days)
	t.Days = slices.Compact(t.Days)
	if len(t.Days) == 0 || t.Days[0] < 0 || t.Days[len(t.Days)-1] > 6 {
		return bad("choose at least one day")
	}
	if len(t.Skip) > 1000 {
		return bad("too many choices")
	}
	if t.Skip == nil {
		t.Skip = []string{}
	}
	if group == Docker {
		t.Restart = false
	}
	if group != Docker && t.On {
		list, _, err := m.look()
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(list, func(s Server) bool { return s.Ready }) {
			return bad("set up update access for a server first")
		}
	}
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	s, err := m.Schedule()
	if err != nil {
		return err
	}
	// It starts with the next time, not with one that has just passed.
	t.Last, t.Due = m.now().Unix(), 0
	s.Zone, s.Groups[group] = zone, t
	return m.store(s)
}

// latest is the newest time of a group that has come, or zero.
func (t Timing) latest(now time.Time) time.Time {
	at, err := time.Parse("15:04", t.Time)
	if err != nil {
		return time.Time{}
	}
	for back := range 8 {
		d := now.AddDate(0, 0, -back)
		x := time.Date(d.Year(), d.Month(), d.Day(), at.Hour(), at.Minute(), 0, 0, now.Location())
		if !x.After(now) && slices.Contains(t.Days, int(x.Weekday())) {
			return x
		}
	}
	return time.Time{}
}

// Watch goes on with an interrupted run, starts what is due, and keeps an eye
// on the servers' access.
func (m *Manager) Watch() {
	m.Resume()
	t := time.NewTicker(20 * time.Second)
	defer t.Stop()
	checked := time.Time{}
	for {
		select {
		case <-m.root.Done():
			return
		case <-t.C:
		}
		m.tick()
		if time.Since(checked) > checkEvery && !m.running() {
			checked = time.Now()
			m.checkAll()
		}
	}
}

func (m *Manager) checkAll() {
	_, access, err := m.look()
	if err != nil {
		return
	}
	for _, a := range access {
		if a.Ready && m.root.Err() == nil && !m.running() {
			_, _ = m.Verify(m.root, a.System) // the page shows what is wrong
		}
	}
}

func (m *Manager) tick() {
	if m.running() {
		return // what is due begins after it
	}
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	s, err := m.Schedule()
	if err != nil {
		log.Printf("patch: %v", err)
		return
	}
	zone, err := time.LoadLocation(s.Zone)
	if err != nil {
		log.Printf("patch: %v", err)
		return
	}
	now := m.now().In(zone)
	for _, g := range groups {
		t := s.Groups[g]
		if !t.On {
			continue
		}
		at := t.latest(now)
		if at.Unix() > t.Last {
			t.Last = at.Unix()
			if now.Sub(at) < late {
				t.Due = at.Unix()
			}
		}
		if t.Due == 0 {
			if t.Last != s.Groups[g].Last {
				s.Groups[g] = t
				_ = m.store(s)
			}
			continue
		}
		if g == Docker && m.vault.Ready() != nil {
			// The owner chose this: containers are updated only while the vault
			// is open, so this waits for as long as it takes.
			s.Groups[g] = t
			_ = m.store(s)
			if n := len(m.guests(t)); n > 0 && !m.told[g] {
				m.told[g] = true
				m.tell("warn", plural(n, "Docker update")+" waiting. They run after you unlock the vault")
			}
			continue
		}
		delete(m.told, g)
		// Stored first, so that a controller that stops here doesn't do it twice.
		t.Due = 0
		s.Groups[g] = t
		if err := m.store(s); err != nil {
			log.Printf("patch: %v", err)
			return
		}
		r := &Run{Group: g, Actor: scheduler, Restart: t.Restart}
		if g == Docker {
			r.Items = m.guests(t)
		} else if r.Items, err = m.due(t); err != nil {
			log.Printf("patch: %v", err)
			return
		}
		if len(r.Items) == 0 {
			continue
		}
		if err := m.begin(r); err != nil {
			m.note(scheduler, "", "Begin: "+title(r), "", err, "")
			m.tell("warn", title(r)+" didn't run: "+err.Error())
			continue
		}
		return // the next group begins when this run has ended
	}
}

// due lists the servers that a schedule covers.
func (m *Manager) due(t Timing) ([]Item, error) {
	list, _, err := m.look()
	var out []Item
	for _, s := range list {
		if s.Ready && !slices.Contains(t.Skip, s.ID) {
			out = append(out, s.item())
		}
	}
	return out, err
}

// guests lists the containers and apps with an update that a schedule covers.
func (m *Manager) guests(t Timing) []Item {
	list, err := m.sys.AllUpdates()
	if err != nil {
		return nil
	}
	var out []Item
	for _, s := range list {
		for _, u := range s.Items {
			if s.Control && u.Can && !slices.Contains(t.Skip, s.ID+"|"+u.Name) {
				out = append(out, Item{System: s.ID, Guest: u.ID, Name: u.Name + " on " + s.Name, State: "waiting"})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b Item) int { return strings.Compare(a.Name, b.Name) })
	return out
}
