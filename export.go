package main

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"time"
)

// The daily summary is saved once a day to METRICAS_EXPORT_DIR, meant for another machine (NFS is
// fine: these are plain files, written whole and renamed), and read back with -import.

const (
	exportKeep    = 30 * 24 * time.Hour
	maxImportSize = 256 << 20 // decompressed
)

var exportName = regexp.MustCompile(`^metricas-daily-(\d{4}-\d{2}-\d{2})\.json\.gz$`)

type dump struct {
	Version  int                           `json:"version"`
	Timezone string                        `json:"timezone"`
	Meta     map[string]string             `json:"meta,omitempty"`
	Days     map[string]map[string]float64 `json:"days"`
	Routes   map[string]map[string]float64 `json:"routes,omitempty"`
}

func (s *store) dump(loc *time.Location) (dump, error) {
	d := dump{Version: 1, Timezone: loc.String(), Meta: map[string]string{}, Routes: map[string]map[string]float64{}}
	var err error
	if d.Days, err = s.dailyAll(); err != nil {
		return d, err
	}
	if v, err := s.metaValue(metaJobsImported); err != nil {
		return d, err
	} else if v != "" {
		d.Meta[metaJobsImported] = v
	}
	rows, err := s.db.Query(`SELECT day, route, hits FROM daily_route`)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var day, r string
		var n float64
		if err := rows.Scan(&day, &r, &n); err != nil {
			return d, err
		}
		if d.Routes[day] == nil {
			d.Routes[day] = map[string]float64{}
		}
		d.Routes[day][r] = n
	}
	return d, rows.Err()
}

// exporter writes one file per local day. It runs beside the collector, so a stuck network disk
// holds back nothing else.
type exporter struct {
	st   *store
	dir  string
	loc  *time.Location
	now  func() time.Time
	busy atomic.Bool
	done string // the last day written
}

// kick starts a write when today's file is missing; a write still running is left alone.
func (e *exporter) kick() {
	if e == nil || !e.busy.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer e.busy.Store(false)
		if err := e.write(); err != nil {
			log.Printf("export: error: %v", err)
		}
	}()
}

func (e *exporter) write() error {
	day := e.now().In(e.loc).Format(dayFmt)
	if day == e.done {
		return nil
	}
	d, err := e.st.dump(e.loc)
	if err != nil {
		return err
	}
	if len(d.Days) == 0 {
		return nil
	}
	tmp, err := os.CreateTemp(e.dir, ".metricas-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // gone after the rename
	z := gzip.NewWriter(tmp)
	err = json.NewEncoder(z).Encode(d)
	for _, f := range []func() error{z.Close, tmp.Sync, tmp.Close} {
		if ferr := f(); err == nil {
			err = ferr
		}
	}
	if err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(e.dir, "metricas-daily-"+day+".json.gz")); err != nil {
		return err
	}
	e.done = day
	e.prune()
	return nil
}

// prune drops files older than exportKeep, except the first of each month.
func (e *exporter) prune() {
	names, err := os.ReadDir(e.dir)
	if err != nil {
		log.Printf("export: error: %v", err)
		return
	}
	for _, n := range names {
		m := exportName.FindStringSubmatch(n.Name())
		if m == nil {
			continue
		}
		d, err := time.Parse(dayFmt, m[1])
		if err != nil || d.Day() == 1 || e.now().Sub(d) < exportKeep {
			continue
		}
		if err := os.Remove(filepath.Join(e.dir, n.Name())); err != nil {
			log.Printf("export: error: %v", err)
		}
	}
}

// load reads a dump (plain or gzip) into the daily summary, all or nothing. Values already there
// stay, unless replace.
func (s *store) load(r io.Reader, loc *time.Location, replace bool) (int, error) {
	br := bufio.NewReader(r)
	var src io.Reader = br
	if b, err := br.Peek(2); err == nil && b[0] == 0x1f && b[1] == 0x8b {
		z, err := gzip.NewReader(br)
		if err != nil {
			return 0, err
		}
		src = z
	}
	var d dump
	dec := json.NewDecoder(io.LimitReader(src, maxImportSize))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&d); err != nil {
		return 0, err
	}
	if d.Version != 1 {
		return 0, fmt.Errorf("version %d, want 1", d.Version)
	}
	if d.Timezone != loc.String() {
		return 0, fmt.Errorf("days in %q, but METRICAS_TIMEZONE is %q", d.Timezone, loc.String())
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	n := 0
	for day, m := range d.Days {
		if err := validDay(day); err != nil {
			return 0, err
		}
		for k, v := range m {
			if !dayMetrics[k] {
				return 0, fmt.Errorf("unknown metric %.40q", k)
			}
			if err := validValue(v); err != nil {
				return 0, fmt.Errorf("%s %s: %v", day, k, err)
			}
			if err := putDay(tx, day, k, v, replace); err != nil {
				return 0, err
			}
			n++
		}
	}
	for day, m := range d.Routes {
		if err := validDay(day); err != nil {
			return 0, err
		}
		for route, v := range m {
			if shape, ok := routeShape(route); !ok || shape != route {
				return 0, fmt.Errorf("route %.80q not allowed", route)
			}
			if err := validValue(v); err != nil {
				return 0, fmt.Errorf("%s %s: %v", day, route, err)
			}
			if _, err := tx.Exec(`INSERT INTO daily_route (day, route, hits) VALUES (?, ?, ?) ON CONFLICT (day, route) DO NOTHING`, day, route, v); err != nil {
				return 0, err
			}
			n++
		}
	}
	for k, v := range d.Meta {
		if k != metaJobsImported {
			return 0, fmt.Errorf("unknown meta %.40q", k)
		}
		if err := validDay(v); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, k, v); err != nil {
			return 0, err
		}
	}
	return n, tx.Commit()
}
