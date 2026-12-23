package health

import (
	"time"

	"github.com/Spacegoose02/den-controller/internal/systems"
)

// Fine samples cover five minutes and are kept for a bit over a week. Coarse
// ones cover an hour and are kept for a bit over a year.
const (
	fine       = 5 * 60
	coarse     = 60 * 60
	fineKept   = 8 * 24 * time.Hour
	coarseKept = 400 * 24 * time.Hour
)

type seriesKey struct{ system, metric, node, name string }

type bucket struct {
	sum, low, high float64
	n              int
}

func (b *bucket) add(v float64) {
	if b.n == 0 {
		b.low, b.high = v, v
	}
	b.sum, b.n = b.sum+v, b.n+1
	b.low, b.high = min(b.low, v), max(b.high, v)
}

// readings lists what a check says, by series.
func readings(s systems.System) map[seriesKey]float64 {
	out := map[seriesKey]float64{}
	put := func(metric, node, name string, v float64, known bool) {
		if known {
			out[seriesKey{s.ID, metric, node, name}] = v
		}
	}
	if away(s) {
		put("up", "", "", 0, true)
		return out
	}
	if !good(s) {
		return out
	}
	put("up", "", "", 100, true)
	d := s.Status.Data
	for _, n := range d.Nodes {
		put("cpu", n.Name, "", n.CPU, n.Online && n.CPU >= 0)
		put("memory", n.Name, "", n.Memory, n.Online && n.Memory >= 0)
		put("temp", n.Name, "Processor", float64(n.Temp), n.Online && n.Temp > 0)
	}
	for _, x := range d.Stores {
		put("temp", x.Node, x.Name, float64(x.Temp), x.Temp > 0)
		put("used", x.Node, x.Name, x.Used/x.Total*100, x.Total > 0)
	}
	for _, u := range d.UPS {
		put("charge", "", u.Name, u.Charge, u.Charge >= 0)
		put("load", "", u.Name, u.Load, u.Load >= 0)
	}
	return out
}

// record adds new checks to the current samples and stores finished ones.
func (m *Monitor) record(fresh []systems.System) error {
	slot := m.now().Unix() / fine * fine
	if m.slot != slot {
		if m.slot > 0 {
			if err := m.flush(slot); err != nil {
				return err
			}
		}
		m.slot = slot
	}
	for _, s := range fresh {
		for k, v := range readings(s) {
			if m.buckets[k] == nil {
				m.buckets[k] = &bucket{}
			}
			m.buckets[k].add(v)
		}
	}
	return nil
}

func (m *Monitor) flush(now int64) error {
	tx, err := m.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for k, b := range m.buckets {
		// The system may have been removed since the reading.
		if _, err := tx.Exec(`INSERT INTO health_series (system_id,metric,node,name) SELECT ?,?,?,? WHERE EXISTS (SELECT 1 FROM systems WHERE id=?) ON CONFLICT DO NOTHING`,
			k.system, k.metric, k.node, k.name, k.system); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO health_samples (series_id,res,at,avg,low,high)
			SELECT id,?,?,?,?,? FROM health_series WHERE system_id=? AND metric=? AND node=? AND name=? ON CONFLICT DO NOTHING`,
			fine, m.slot, b.sum/float64(b.n), b.low, b.high, k.system, k.metric, k.node, k.name); err != nil {
			return err
		}
	}
	// Sum up every finished hour that isn't yet, also after the controller was off for a while.
	hour := now / coarse * coarse
	if _, err := tx.Exec(`INSERT INTO health_samples (series_id,res,at,avg,low,high)
		SELECT s.series_id, ?1, s.at/?1*?1, avg(s.avg), min(s.low), max(s.high) FROM health_samples s
		WHERE s.res=?2 AND s.at<?3 AND s.at>=COALESCE((SELECT max(at)+?1 FROM health_samples x WHERE x.series_id=s.series_id AND x.res=?1), 0)
		GROUP BY s.series_id, s.at/?1 ON CONFLICT DO NOTHING`, coarse, fine, hour); err != nil {
		return err
	}
	for res, kept := range map[int]time.Duration{fine: fineKept, coarse: coarseKept} {
		if _, err := tx.Exec(`DELETE FROM health_samples WHERE res=? AND at<?`, res, now-int64(kept.Seconds())); err != nil {
			return err
		}
	}
	// A disk or node that is gone takes its name along once its last sample is.
	if _, err := tx.Exec(`DELETE FROM health_series WHERE NOT EXISTS (SELECT 1 FROM health_samples WHERE series_id=health_series.id)`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM health_alerts WHERE ended_at>0 AND ended_at<?`, now-int64(coarseKept.Seconds())); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	clear(m.buckets)
	return nil
}

// Series is the history of one reading. Each point is time, average, lowest and highest.
type Series struct {
	Metric string       `json:"metric"` // up, cpu, memory, temp, used, charge or load
	Node   string       `json:"node"`
	Name   string       `json:"name"`
	Points [][4]float64 `json:"points"`
}

// Ranges are the spans that History takes, with the time each point covers.
var Ranges = map[string]struct {
	Span time.Duration
	Res  int
}{
	"day":   {24 * time.Hour, fine},
	"week":  {7 * 24 * time.Hour, coarse},
	"month": {30 * 24 * time.Hour, 4 * coarse},
	"year":  {365 * 24 * time.Hour, 24 * coarse},
}

// History is what one system's charts draw.
type History struct {
	From int64    `json:"from"`
	To   int64    `json:"to"`
	Step int      `json:"step"` // seconds between points when none is missing
	List []Series `json:"list"`
}

// History reads one system's samples. rng is a key of Ranges.
func (m *Monitor) History(system, rng string) (*History, error) {
	r := Ranges[rng]
	now := m.now()
	h := &History{From: now.Add(-r.Span).Unix(), To: now.Unix(), Step: r.Res, List: []Series{}}
	res := fine
	if r.Res >= coarse {
		res = coarse
	}
	rows, err := m.db.Query(`SELECT s.id,s.metric,s.node,s.name,x.at/?1*?1 AS t,avg(x.avg),min(x.low),max(x.high)
		FROM health_series s JOIN health_samples x ON x.series_id=s.id AND x.res=?2 AND x.at>=?3
		WHERE s.system_id=?4 GROUP BY s.id,t ORDER BY s.metric,s.node,s.name COLLATE NOCASE,s.id,t`, r.Res, res, h.From, system)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	last := int64(0)
	for rows.Next() {
		var id int64
		var x Series
		var p [4]float64
		if err := rows.Scan(&id, &x.Metric, &x.Node, &x.Name, &p[0], &p[1], &p[2], &p[3]); err != nil {
			return nil, err
		}
		if id != last {
			h.List = append(h.List, x)
			last = id
		}
		l := &h.List[len(h.List)-1]
		l.Points = append(l.Points, p)
	}
	return h, rows.Err()
}
