package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fill stores one full day of buckets, each with the same values.
func fill(t *testing.T, st *store, day time.Time, vals map[string]float64) {
	t.Helper()
	for b := day; b.Before(day.AddDate(0, 0, 1)); b = b.Add(bucketSize) {
		add(t, st, b, vals)
	}
}

func daySum(t *testing.T, st *store, day time.Time, metric string) (float64, bool) {
	t.Helper()
	all, err := st.dailyAll()
	if err != nil {
		t.Fatal(err)
	}
	v, ok := all[day.Format(dayFmt)][metric]
	return v, ok
}

// The month and the year come from the daily summary; late buckets still change recent days, and
// days further back are kept even if their samples are gone.
func TestRollupAndPeriods(t *testing.T) {
	loc := sp(t)
	st := testStore(t)
	today := time.Date(2026, 12, 1, 0, 0, 0, 0, loc)
	d := func(n int) time.Time { return today.AddDate(0, 0, n) }
	add(t, st, d(-40).Add(5*time.Hour), map[string]float64{"bytes_media": 7e9, "jobs_total": 10, "live": 50})
	add(t, st, d(-20).Add(23*time.Hour), map[string]float64{"bytes_media": 2e9, "jobs_total": 5, "live": 30}) // 02:00 UTC of the next day
	add(t, st, d(-3), map[string]float64{"bytes_media": 1e9, "jobs_total": 3})
	add(t, st, d(0).Add(9*time.Hour), map[string]float64{"bytes_media": 4e9, "jobs_total": 1, "live": 3})

	v, err := buildView(st, loc)
	if err != nil {
		t.Fatal(err)
	}
	for p, want := range map[int]float64{pH: 4e9, pW: 5e9, pM: 7e9, pY: 14e9} {
		if got := v.P[p].bytes(); got != want {
			t.Errorf("period %d: %v bytes, want %v", p, got, want)
		}
	}
	if len(v.P[pH].Slots) != 24 || len(v.P[pM].Slots) != 30 || len(v.P[pY].Slots) != 12 || len(v.Calendar) != 365 {
		t.Fatalf("slots %d %d %d, calendar %d", len(v.P[pH].Slots), len(v.P[pM].Slots), len(v.P[pY].Slots), len(v.Calendar))
	}
	if !v.P[pH].Slots[9].hasNet() || v.P[pH].Slots[10].hasNet() || !v.P[pH].Slots[9].Current {
		t.Error("hours of today")
	}
	y := v.P[pY].Slots
	if !y[0].At.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, loc)) || y[9].bytes() != 7e9 || y[10].bytes() != 3e9 || y[11].bytes() != 4e9 || y[8].hasNet() {
		t.Errorf("months: %+v", y)
	}
	if v.P[pY].LiveMax != 50 || v.P[pM].LiveMax != 30 || v.RecLive.Value != 50 || v.P[pM].PeakBytes != 4e9 {
		t.Errorf("maxima: %v %v %v %v", v.P[pY].LiveMax, v.P[pM].LiveMax, v.RecLive, v.P[pM].PeakBytes)
	}
	if len(v.Months) != 3 || !v.Months[0].Current || v.Months[2].At.Month() != time.October {
		t.Errorf("month table: %+v", v.Months)
	}
	if got, _ := daySum(t, st, d(-20), "bytes_media"); got != 2e9 {
		t.Errorf("a day must be the local one: %v", got)
	}

	// A late bucket yesterday counts; the samples of an old day may go, its summary stays.
	add(t, st, d(-1).Add(time.Hour), map[string]float64{"bytes_media": 1e9})
	if _, err := st.db.Exec(`DELETE FROM sample WHERE bucket < ?`, d(-10).Unix()); err != nil {
		t.Fatal(err)
	}
	if v, err = buildView(st, loc); err != nil || v.P[pW].bytes() != 6e9 || v.P[pY].bytes() != 15e9 {
		t.Fatalf("after: %v %v %v", err, v.P[pW].bytes(), v.P[pY].bytes())
	}
}

// Clocks changed in São Paulo until 2019: a 23-hour day is still one day and one column.
func TestDaylightSaving(t *testing.T) {
	loc := sp(t)
	st := testStore(t)
	start := time.Date(2018, 11, 3, 0, 0, 0, 0, loc) // the 4th has no midnight: it starts at 01:00
	for i := 0; i < 4; i++ {
		add(t, st, start.AddDate(0, 0, i).Add(12*time.Hour), map[string]float64{"bytes_media": 1e9})
	}
	v, err := buildView(st, loc)
	if err != nil {
		t.Fatal(err)
	}
	for i, s := range v.P[pW].Slots[3:] {
		if s.bytes() != 1e9 {
			t.Errorf("slot %d (%s) = %v", i, s.At, s.bytes())
		}
	}
	if len(v.Calendar) != 365 || v.P[pY].bytes() != 4e9 {
		t.Errorf("calendar %d, year %v", len(v.Calendar), v.P[pY].bytes())
	}
}

// The comparison uses the same stretch of the period before, and only when both are covered.
func TestCompare(t *testing.T) {
	loc := sp(t)
	st := testStore(t)
	today := time.Date(2026, 12, 1, 0, 0, 0, 0, loc)
	fill(t, st, today.AddDate(0, 0, -1), map[string]float64{"bytes_media": 100})
	for b := today; b.Before(today.Add(6 * time.Hour)); b = b.Add(bucketSize) {
		add(t, st, b, map[string]float64{"bytes_media": 150})
	}
	v, err := buildView(st, loc)
	if err != nil {
		t.Fatal(err)
	}
	if p := v.P[pH]; !p.HasCmp || !near(p.Change, 0.5) {
		t.Fatalf("today: %v %v", p.HasCmp, p.Change)
	}
	for _, i := range []int{pW, pM, pY} {
		if v.P[i].HasCmp {
			t.Errorf("period %d compared without a period before", i)
		}
	}
	if got := change(v.P[pH], "h", translations["pt"]); got != "+50% que ontem até esta hora" {
		t.Error(got)
	}
	down := v.P[pH]
	down.Change = -0.04
	if got := change(down, "w", translations["en"]); got != "−4% vs the 7 days before" {
		t.Error(got)
	}
	down.Change = 0.001
	if got := change(down, "h", translations["en"]); got != "same as yesterday up to this time" {
		t.Error(got)
	}
}

// The export reads back into an empty database, and the buckets a new database collects never
// replace restored days that cover more time.
func TestExportAndRestore(t *testing.T) {
	loc := sp(t)
	st := testStore(t)
	today := time.Date(2026, 12, 1, 0, 0, 0, 0, loc)
	fill(t, st, today.AddDate(0, 0, -1), map[string]float64{"bytes_media": 100, "jobs_total": 1})
	add(t, st, today.Add(time.Hour), map[string]float64{"bytes_media": 5})
	if err := st.saveRoutes(today.Add(time.Hour), map[string]float64{"/inbox": 9}, today, today.AddDate(0, 0, -8)); err != nil {
		t.Fatal(err)
	}
	if err := st.saveSpace(today, []spaceItem{{"redis", 42}}); err != nil {
		t.Fatal(err)
	}
	if _, err := buildView(st, loc); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for _, old := range []string{"2026-10-01", "2026-10-15", "2026-11-20"} { // first of a month, old, recent
		if err := os.WriteFile(filepath.Join(dir, "metricas-daily-"+old+".json.gz"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "other.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e := &exporter{st: st, dir: dir, loc: loc, now: func() time.Time { return today.Add(2 * time.Hour) }}
	if err := e.write(); err != nil {
		t.Fatal(err)
	}
	var names []string
	ents, _ := os.ReadDir(dir)
	for _, n := range ents {
		names = append(names, n.Name())
	}
	if got := strings.Join(names, " "); got != "metricas-daily-2026-10-01.json.gz metricas-daily-2026-11-20.json.gz metricas-daily-2026-12-01.json.gz other.txt" {
		t.Fatal(got)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "metricas-daily-2026-12-01.json.gz"))
	if err != nil {
		t.Fatal(err)
	}
	back := testStore(t)
	if _, err := back.load(bytes.NewReader(raw), loc, false); err != nil {
		t.Fatal(err)
	}
	add(t, back, today.AddDate(0, 0, -1).Add(23*time.Hour), map[string]float64{"bytes_media": 100, "jobs_total": 1}) // all the new one saw
	add(t, back, today.Add(3*time.Hour), map[string]float64{"bytes_media": 1})
	v, err := buildView(back, loc)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := daySum(t, back, today.AddDate(0, 0, -1), "bytes_media"); got != 14400 {
		t.Errorf("restored day replaced: %v", got)
	}
	if got, _ := daySum(t, back, today, "space_redis"); got != 42 {
		t.Errorf("space: %v", got)
	}
	if len(v.P[pY].Routes) != 1 || v.P[pY].Routes[0].Hits != 9 || !localDay(v.Since).Equal(today.AddDate(0, 0, -1)) {
		t.Errorf("routes %+v since %s", v.P[pY].Routes, v.Since)
	}
	// a directory that is gone is an error, not a crash
	e.done, e.dir = "", filepath.Join(dir, "gone")
	if err := e.write(); err == nil {
		t.Error("write to a missing directory succeeded")
	}
	var none *exporter
	none.kick()
}

// Sidekiq's own daily count can fill the days before the exporter.
func TestImportJobs(t *testing.T) {
	loc := sp(t)
	st := testStore(t)
	today := time.Date(2026, 12, 1, 0, 0, 0, 0, loc)
	add(t, st, today.AddDate(0, 0, -15).Add(23*time.Hour), map[string]float64{"jobs_total": 7}) // a partial first day
	add(t, st, today.Add(time.Hour), map[string]float64{"jobs_total": 1})
	if _, err := buildView(st, loc); err != nil {
		t.Fatal(err)
	}
	in := `{"version":1,"timezone":"America/Sao_Paulo","meta":{"jobs_imported_until":"2026-11-16"},"days":{"2026-09-07":{"jobs_total":500},"2026-11-16":{"jobs_total":900}}}`
	if n, err := st.load(strings.NewReader(in), loc, false); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if got, _ := daySum(t, st, today.AddDate(0, 0, -15), "jobs_total"); got != 7 {
		t.Errorf("replaced without -replace: %v", got)
	}
	if _, err := st.load(strings.NewReader(in), loc, true); err != nil {
		t.Fatal(err)
	}
	v, err := buildView(st, loc)
	if err != nil {
		t.Fatal(err)
	}
	if got := v.P[pY].jobs(); got != 1401 {
		t.Errorf("year jobs = %v", got)
	}
	if s := v.P[pY].Slots[8]; s.hasNet() || !s.hasJobs() {
		t.Error("September must have tasks and no traffic")
	}
	p := buildPage(v, nil, "pt", loc, today.Add(2*time.Hour))
	if len(p.JobsNote) != 2 || !strings.Contains(p.JobsNote[1].Text, "16/11/2026") {
		t.Errorf("notes: %+v", p.JobsNote)
	}
	if p.MonthRows[len(p.MonthRows)-1].Bytes != "–" || p.MonthRows[len(p.MonthRows)-1].Jobs != "500" {
		t.Errorf("month row: %+v", p.MonthRows)
	}
}

func TestImportRefuses(t *testing.T) {
	loc := sp(t)
	day := func(s string) string {
		return `{"version":1,"timezone":"America/Sao_Paulo","days":{"2026-11-16":{` + s + `}}}`
	}
	for _, bad := range []string{
		``, `{`, `{"version":2,"timezone":"America/Sao_Paulo"}`, `{"version":1,"timezone":"UTC"}`,
		`{"version":1,"timezone":"America/Sao_Paulo","x":1}`,
		day(`"nope":1`), day(`"bytes_web":-1`), day(`"bytes_web":1e300`), day(`"live":1`),
		`{"version":1,"timezone":"America/Sao_Paulo","days":{"16/11/2026":{"bytes_web":1}}}`,
		`{"version":1,"timezone":"America/Sao_Paulo","routes":{"2026-11-16":{"/wp-login.php":1}}}`,
		`{"version":1,"timezone":"America/Sao_Paulo","meta":{"other":"2026-11-16"}}`,
	} {
		st := testStore(t)
		in := bad
		if strings.Contains(bad, `"days"`) { // a good value beside the bad one: nothing may stay
			in = strings.Replace(bad, `"days":{`, `"days":{"2026-01-01":{"bytes_web":1},`, 1)
		}
		if _, err := st.load(strings.NewReader(in), loc, true); err == nil {
			t.Errorf("accepted %s", in)
		}
		if all, _ := st.dailyAll(); len(all) != 0 {
			t.Errorf("%s left %v", in, all)
		}
	}
	// gzip is read too
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	fmt.Fprint(z, day(`"bytes_web":1`))
	z.Close()
	if n, err := testStore(t).load(&b, loc, false); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}

// The busiest shapes of each day stay after route_hit drops them.
func TestDailyRoutes(t *testing.T) {
	st := testStore(t)
	day := time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC)
	add(t, st, day.Add(time.Hour), map[string]float64{"bytes_web": 1})
	if err := st.saveRoutes(day.Add(time.Hour), map[string]float64{"/inbox": 30}, day, day.AddDate(0, 0, -8)); err != nil {
		t.Fatal(err)
	}
	if _, err := buildView(st, time.UTC); err != nil {
		t.Fatal(err)
	}
	later := day.AddDate(0, 0, 12)
	add(t, st, later, map[string]float64{"bytes_web": 1})
	if err := st.saveRoutes(later, map[string]float64{"/inbox": 5, "/": 2}, later, later.Add(-routeKeep)); err != nil {
		t.Fatal(err)
	}
	v, err := buildView(st, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	if r := v.P[pW].Routes; len(r) != 2 || r[0].Hits != 5 {
		t.Errorf("week: %+v", r)
	}
	if r := v.P[pM].Routes; len(r) != 2 || r[0].Hits != 35 {
		t.Errorf("month: %+v", r)
	}
}

func TestSpaceOverTime(t *testing.T) {
	loc := sp(t)
	st := testStore(t)
	today := time.Date(2026, 12, 1, 0, 0, 0, 0, loc)
	add(t, st, today.Add(time.Hour), map[string]float64{"bytes_web": 1})
	for i, b := range []int64{100 << 30, 110 << 30, 120 << 30} {
		if err := st.saveSpace(today.AddDate(0, 0, i-2), []spaceItem{{"postgresql", b / 2}, {"media", b / 2}}); err != nil {
			t.Fatal(err)
		}
	}
	v, err := buildView(st, loc)
	if err != nil {
		t.Fatal(err)
	}
	if s := v.P[pY].Space; s[10].Bytes != 110<<30 || s[11].Bytes != 120<<30 || s[9].Bytes != 0 {
		t.Errorf("months: %+v", s)
	}
	c := spaceCharts(v, "pt", translations["pt"])
	if len(c) != 2 || c[0].K != "m" || c[1].Bars[11].H != 100 || !c[1].Bars[9].None {
		t.Errorf("charts: %+v", c)
	}
	// only a recent answer is recorded as today's size
	r := newSpaceReader("http://x")
	r.last.Store(&[]spaceItem{{"redis", 1}})
	r.at.Store(today.Unix())
	if len(r.fresh(today.Add(30*time.Minute))) != 1 || r.fresh(today.Add(2*time.Hour)) != nil || (*spaceReader)(nil).fresh(today) != nil {
		t.Error("fresh")
	}
}

// What the page builds must be JSON-safe numbers: an exported dump always encodes.
func TestDumpEncodes(t *testing.T) {
	st := testStore(t)
	add(t, st, time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC), map[string]float64{"bytes_web": 1, "live": 2})
	if _, err := buildView(st, time.UTC); err != nil {
		t.Fatal(err)
	}
	d, err := st.dump(time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(d)
	if err != nil || !strings.Contains(string(b), `"2026-11-16"`) {
		t.Fatal(string(b), err)
	}
	for k := range d.Days["2026-11-16"] {
		if !dayMetrics[k] {
			t.Errorf("%s is written but an import would refuse it", k)
		}
	}
}
