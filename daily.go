package main

import (
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"
)

// The daily summary: one value per (local day, metric), kept forever. The month and the year are
// read from here, so the page never adds up years of 10-minute buckets, and it is what the export
// saves elsewhere (docs/decisions/0004-daily-summary.md).
const dailySchema = `
CREATE TABLE IF NOT EXISTS daily (
	day    TEXT NOT NULL, -- local day, 2006-01-02
	metric TEXT NOT NULL,
	value  REAL NOT NULL,
	PRIMARY KEY (day, metric)
) WITHOUT ROWID;
-- the busiest route shapes of each day (top routeDayKeep)
CREATE TABLE IF NOT EXISTS daily_route (
	day   TEXT NOT NULL,
	route TEXT NOT NULL,
	hits  REAL NOT NULL,
	PRIMARY KEY (day, route)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
) WITHOUT ROWID;
`

const (
	dayFmt       = "2006-01-02"
	routeDayKeep = 40
	routeDays    = 7 // route_hit holds 8 days: today and the 6 before are still whole

	// values of a day that are not sums of samples
	dNetSecs   = "net_secs"  // seconds the edge logs answered for
	dPromSecs  = "prom_secs" // seconds Prometheus answered for
	dPeakBytes = "peak_bytes"
	dPeakAt    = "peak_at" // unix seconds
	dLiveMax   = "live_max"
	dLiveAt    = "live_at"
	spacePfx   = "space_"

	// metaJobsImported is the last day whose job total came from an import (Sidekiq's own count)
	metaJobsImported = "jobs_imported_until"
)

// dayMetrics is everything a day may hold; an import with anything else is refused.
var dayMetrics = func() map[string]bool {
	m := map[string]bool{dNetSecs: true, dPromSecs: true, dPeakBytes: true, dPeakAt: true, dLiveMax: true, dLiveAt: true}
	for _, k := range metricKeys {
		if !gauges[k] {
			m[k] = true
		}
	}
	for _, k := range spaceKeys {
		m[spacePfx+k] = true
	}
	return m
}()

// fromProm says which source's coverage a day value belongs to.
func fromProm(k string) bool {
	return strings.HasPrefix(k, "jobs_") || strings.HasPrefix(k, "live_") || k == dPromSecs
}

func localDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// rollup adds the samples up into the daily summary: every day on the first run, then the days a
// late bucket can still change (maxGap). It never replaces a day's numbers by others that cover
// less time, so days restored from an export survive a half-empty new database.
func (s *store) rollup(loc *time.Location, through time.Time) error {
	from := localDay(through.Add(-s.maxGap).In(loc)).AddDate(0, 0, -1)
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM daily WHERE metric IN (?, ?)`, dNetSecs, dPromSecs).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		first, err := s.first()
		if err != nil || first.IsZero() {
			return err
		}
		from = localDay(first.In(loc))
	}
	samples, err := s.samples(from)
	if err != nil {
		return err
	}
	got, err := s.collectedSources(from)
	if err != nil {
		return err
	}
	days := map[string]map[string]float64{}
	at := func(b int64) map[string]float64 {
		k := time.Unix(b, 0).In(loc).Format(dayFmt)
		if days[k] == nil {
			days[k] = map[string]float64{}
		}
		return days[k]
	}
	for b, src := range got {
		if src["loki"] {
			at(b)[dNetSecs] += bucketSize.Seconds()
		}
		if src["prometheus"] {
			at(b)[dPromSecs] += bucketSize.Seconds()
		}
	}
	for b, m := range samples {
		d := at(b)
		var bb float64
		for k, v := range m {
			if !gauges[k] {
				d[k] += v
			}
		}
		for _, k := range bytesMetrics {
			bb += m[k]
		}
		if bb > d[dPeakBytes] || (bb > 0 && bb == d[dPeakBytes] && float64(b) < d[dPeakAt]) {
			d[dPeakBytes], d[dPeakAt] = bb, float64(b)
		}
		if l := m["live"]; l > d[dLiveMax] || (l > 0 && l == d[dLiveMax] && float64(b) < d[dLiveAt]) {
			d[dLiveMax], d[dLiveAt] = l, float64(b)
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	for day, m := range days {
		net, err := dayValue(tx, day, dNetSecs)
		if err != nil {
			return err
		}
		prom, err := dayValue(tx, day, dPromSecs)
		if err != nil {
			return err
		}
		for k, v := range m {
			if (fromProm(k) && m[dPromSecs] < prom) || (!fromProm(k) && m[dNetSecs] < net) {
				continue
			}
			if err := putDay(tx, day, k, v, true); err != nil {
				return err
			}
		}
	}
	if err := rollupRoutes(tx, loc, through); err != nil {
		return err
	}
	return tx.Commit()
}

func dayValue(tx *sql.Tx, day, metric string) (float64, error) {
	var v float64
	err := tx.QueryRow(`SELECT value FROM daily WHERE day = ? AND metric = ?`, day, metric).Scan(&v)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return v, err
}

func putDay(tx *sql.Tx, day, metric string, v float64, replace bool) error {
	q := `INSERT INTO daily (day, metric, value) VALUES (?, ?, ?) ON CONFLICT (day, metric) DO NOTHING`
	if replace {
		q = `INSERT INTO daily (day, metric, value) VALUES (?, ?, ?) ON CONFLICT (day, metric) DO UPDATE SET value = excluded.value`
	}
	_, err := tx.Exec(q, day, metric, v)
	return err
}

// rollupRoutes keeps each recent day's busiest route shapes, before route_hit drops them. A day
// with fewer hits than already kept (a new database after a restore) is left alone.
func rollupRoutes(tx *sql.Tx, loc *time.Location, through time.Time) error {
	today := localDay(through.Add(-time.Second).In(loc))
	for i := 0; i < routeDays; i++ {
		d := today.AddDate(0, 0, -i)
		day := d.Format(dayFmt)
		sums, err := scanSums(tx.Query(`SELECT route, sum(hits) FROM route_hit WHERE bucket >= ? AND bucket < ? GROUP BY route`, d.Unix(), d.AddDate(0, 0, 1).Unix()))
		if err != nil {
			return err
		}
		var had, now float64
		if err := tx.QueryRow(`SELECT coalesce(sum(hits), 0) FROM daily_route WHERE day = ?`, day).Scan(&had); err != nil {
			return err
		}
		top := rank(sums, routeDayKeep)
		for _, r := range top {
			now += r.Hits
		}
		if len(top) == 0 || now < had {
			continue
		}
		if _, err := tx.Exec(`DELETE FROM daily_route WHERE day = ?`, day); err != nil {
			return err
		}
		for _, r := range top {
			if _, err := tx.Exec(`INSERT INTO daily_route (day, route, hits) VALUES (?, ?, ?)`, day, r.Path, r.Hits); err != nil {
				return err
			}
		}
	}
	return nil
}

func scanSums(rows *sql.Rows, err error) (map[string]float64, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]float64{}
	for rows.Next() {
		var r string
		var n float64
		if err := rows.Scan(&r, &n); err != nil {
			return nil, err
		}
		out[r] = n
	}
	return out, rows.Err()
}

// saveSpace keeps the day's latest sizes.
func (s *store) saveSpace(day time.Time, items []spaceItem) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	for _, it := range items {
		if err := putDay(tx, day.Format(dayFmt), spacePfx+it.Key, float64(it.Bytes), true); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// dailyAll is the whole summary: day -> metric -> value. Ten years are ~100k rows.
func (s *store) dailyAll() (map[string]map[string]float64, error) {
	rows, err := s.db.Query(`SELECT day, metric, value FROM daily`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]float64{}
	for rows.Next() {
		var d, m string
		var v float64
		if err := rows.Scan(&d, &m, &v); err != nil {
			return nil, err
		}
		if out[d] == nil {
			out[d] = map[string]float64{}
		}
		out[d][m] = v
	}
	return out, rows.Err()
}

// dailyRoutes adds up the kept shapes of the days from `from` to `to` (inclusive).
func (s *store) dailyRoutes(from, to time.Time) (map[string]float64, error) {
	return scanSums(s.db.Query(`SELECT route, sum(hits) FROM daily_route WHERE day >= ? AND day <= ? GROUP BY route`, from.Format(dayFmt), to.Format(dayFmt)))
}

func (s *store) metaValue(key string) (string, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

// bytesBetween adds up the bytes sent in [from, to) and says what share of that time the edge
// logs answered for (0-1).
func (s *store) bytesBetween(from, to time.Time) (sum, covered float64, err error) {
	if !to.After(from) {
		return 0, 0, nil
	}
	q := `SELECT coalesce(sum(value), 0) FROM sample WHERE metric IN (?, ?, ?) AND bucket >= ? AND bucket < ?`
	if err = s.db.QueryRow(q, bytesMetrics[0], bytesMetrics[1], bytesMetrics[2], from.Unix(), to.Unix()).Scan(&sum); err != nil {
		return 0, 0, err
	}
	var n float64
	if err = s.db.QueryRow(`SELECT count(*) FROM collected WHERE source = 'loki' AND bucket >= ? AND bucket < ?`, from.Unix(), to.Unix()).Scan(&n); err != nil {
		return 0, 0, err
	}
	return sum, n * bucketSize.Seconds() / to.Sub(from).Seconds(), nil
}

func validDay(d string) error {
	t, err := time.Parse(dayFmt, d)
	if err != nil || t.Year() < 2000 || t.Year() > 2200 {
		return fmt.Errorf("bad day %.20q", d)
	}
	return nil
}

func validValue(v float64) error {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1e18 {
		return fmt.Errorf("bad value %v", v)
	}
	return nil
}
