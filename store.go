package main

import (
	"database/sql"
	"fmt"
	"net/url"
	"strings"
	"time"

	_ "modernc.org/sqlite" // the "sqlite" driver, pure Go (CGO_ENABLED=0)
)

// store keeps one value per (10-minute bucket, metric). It is the only long-term copy of the
// numbers: Prometheus and Loki keep days, the page shows records since the first bucket.
// See docs/decisions/0002-sqlite-on-local-disk.md for why the file must not live on NFS.
type store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS sample (
	bucket INTEGER NOT NULL, -- bucket start, unix seconds UTC, multiple of 600
	metric TEXT    NOT NULL,
	value  REAL    NOT NULL,
	PRIMARY KEY (bucket, metric)
) WITHOUT ROWID;
-- one row per bucket and source that answered; a source missing here = no data for that bucket
CREATE INDEX IF NOT EXISTS sample_metric ON sample (metric, bucket);
CREATE TABLE IF NOT EXISTS collected (
	bucket INTEGER NOT NULL,
	source TEXT    NOT NULL,
	at     INTEGER NOT NULL,
	PRIMARY KEY (bucket, source)
) WITHOUT ROWID;
-- the busiest route shapes per bucket (routes.go); kept for routeKeep only
CREATE TABLE IF NOT EXISTS route_hit (
	bucket INTEGER NOT NULL,
	route  TEXT    NOT NULL,
	hits   REAL    NOT NULL,
	PRIMARY KEY (bucket, route)
) WITHOUT ROWID;
`

func openStore(path string) (*store, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(10000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "temp_store(MEMORY)") // the root filesystem is read-only: no temp files
	db, err := sql.Open("sqlite", "file:"+path+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // one writer, and reads are small: no contention worth a second connection
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("%s: %v", path, err)
	}
	return &store{db: db}, nil
}

func (s *store) Close() error { return s.db.Close() }

// save writes one bucket of one source in a single transaction: the values and the mark that
// the source answered. A bucket collected again (backfill, retry) replaces its old values.
func (s *store) save(bucket time.Time, source string, values map[string]float64, at time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	b := bucket.Unix()
	for k, v := range values {
		if _, err := tx.Exec(`INSERT INTO sample (bucket, metric, value) VALUES (?, ?, ?)
			ON CONFLICT (bucket, metric) DO UPDATE SET value = excluded.value`, b, k, v); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO collected (bucket, source, at) VALUES (?, ?, ?)
		ON CONFLICT (bucket, source) DO UPDATE SET at = excluded.at`, b, source, at.Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// has tells whether a source already answered for a bucket.
func (s *store) has(bucket time.Time, source string) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM collected WHERE bucket = ? AND source = ?`, bucket.Unix(), source).Scan(&n)
	return n > 0, err
}

// samples returns every value from `from` (inclusive) on, by bucket and metric.
func (s *store) samples(from time.Time) (map[int64]map[string]float64, error) {
	rows, err := s.db.Query(`SELECT bucket, metric, value FROM sample WHERE bucket >= ?`, from.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]map[string]float64{}
	for rows.Next() {
		var b int64
		var m string
		var v float64
		if err := rows.Scan(&b, &m, &v); err != nil {
			return nil, err
		}
		if out[b] == nil {
			out[b] = map[string]float64{}
		}
		out[b][m] = v
	}
	return out, rows.Err()
}

// collectedSources returns, per bucket from `from` on, which sources answered.
func (s *store) collectedSources(from time.Time) (map[int64]map[string]bool, error) {
	rows, err := s.db.Query(`SELECT bucket, source FROM collected WHERE bucket >= ?`, from.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]map[string]bool{}
	for rows.Next() {
		var b int64
		var src string
		if err := rows.Scan(&b, &src); err != nil {
			return nil, err
		}
		if out[b] == nil {
			out[b] = map[string]bool{}
		}
		out[b][src] = true
	}
	return out, rows.Err()
}

// first is the oldest bucket with any data (zero time when there is none).
func (s *store) first() (time.Time, error) {
	var b sql.NullInt64
	if err := s.db.QueryRow(`SELECT min(bucket) FROM collected`).Scan(&b); err != nil || !b.Valid {
		return time.Time{}, err
	}
	return time.Unix(b.Int64, 0).UTC(), nil
}

// last is the newest bucket with any data (zero time when there is none).
func (s *store) last() (time.Time, error) {
	var b sql.NullInt64
	if err := s.db.QueryRow(`SELECT max(bucket) FROM collected`).Scan(&b); err != nil || !b.Valid {
		return time.Time{}, err
	}
	return time.Unix(b.Int64, 0).UTC(), nil
}

// dailyTotals sums each metric per local day over all history, for the records. The day is
// computed in Go (the zone may have rules SQLite does not know), so this reads every row; at
// one row per metric per 10 minutes that is ~1M rows a year, fine for a 10-minute job.
func (s *store) dailyTotals(loc *time.Location, metrics []string) (map[string]map[string]float64, error) {
	want := map[string]bool{}
	args := make([]any, len(metrics))
	marks := make([]string, len(metrics))
	for i, m := range metrics {
		want[m] = true
		args[i], marks[i] = m, "?"
	}
	// #nosec G202 -- only "?" placeholders are joined; the values go as arguments
	rows, err := s.db.Query(`SELECT bucket, metric, value FROM sample WHERE metric IN (`+strings.Join(marks, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]float64{} // day "2006-01-02" -> metric -> sum
	for rows.Next() {
		var b int64
		var m string
		var v float64
		if err := rows.Scan(&b, &m, &v); err != nil {
			return nil, err
		}
		if !want[m] {
			continue
		}
		day := time.Unix(b, 0).In(loc).Format("2006-01-02")
		if out[day] == nil {
			out[day] = map[string]float64{}
		}
		out[day][m] += v
	}
	return out, rows.Err()
}

// maxBucketSum returns the bucket where the sum of the given metrics was largest, and that sum.
func (s *store) maxBucketSum(metrics []string) (float64, time.Time, error) {
	if len(metrics) == 0 {
		return 0, time.Time{}, nil
	}
	args := make([]any, len(metrics))
	marks := make([]string, len(metrics))
	for i, m := range metrics {
		args[i], marks[i] = m, "?"
	}
	// #nosec G202 -- only "?" placeholders are joined; the values go as arguments
	q := `SELECT bucket, sum(value) AS v FROM sample WHERE metric IN (` + strings.Join(marks, ",") + `)
		GROUP BY bucket ORDER BY v DESC, bucket ASC LIMIT 1`
	var b int64
	var v float64
	err := s.db.QueryRow(q, args...).Scan(&b, &v)
	if err == sql.ErrNoRows {
		return 0, time.Time{}, nil
	}
	if err != nil {
		return 0, time.Time{}, err
	}
	return v, time.Unix(b, 0).UTC(), nil
}

// saveRoutes writes one bucket's ranking and the mark that it was read, together, and drops
// rankings older than `before`.
func (s *store) saveRoutes(bucket time.Time, hits map[string]float64, at, before time.Time) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	b := bucket.Unix()
	if _, err := tx.Exec(`DELETE FROM route_hit WHERE bucket = ? OR bucket < ?`, b, before.Unix()); err != nil {
		return err
	}
	for r, n := range hits {
		if _, err := tx.Exec(`INSERT INTO route_hit (bucket, route, hits) VALUES (?, ?, ?)`, b, r, n); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`INSERT INTO collected (bucket, source, at) VALUES (?, ?, ?)
		ON CONFLICT (bucket, source) DO UPDATE SET at = excluded.at`, b, routeSource, at.Unix()); err != nil {
		return err
	}
	return tx.Commit()
}

// routeSums adds up the hits per route for buckets in [from, to).
func (s *store) routeSums(from, to time.Time) (map[string]float64, error) {
	rows, err := s.db.Query(`SELECT route, sum(hits) FROM route_hit WHERE bucket >= ? AND bucket < ? GROUP BY route`, from.Unix(), to.Unix())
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
