package main

import (
	"time"
)

// Metric groups the page adds up.
var (
	bytesMetrics = []string{"bytes_media", "bytes_web", "bytes_fed"}
	reqMetrics   = []string{"req_media", "req_web", "req_fed", "req_stream"}
)

// totals are the sums of a period.
type totals struct {
	Sum       map[string]float64 // metric -> sum over the period
	LokiSecs  float64            // seconds of the period the edge logs answered for (average speed)
	PeakBytes float64            // bytes in the busiest bucket
	PeakAt    time.Time          // start of that bucket
	LiveMax   float64            // most connections at a bucket end
	LiveAt    time.Time          // start of that bucket
}

func (t totals) bytes() float64 {
	return t.Sum["bytes_media"] + t.Sum["bytes_web"] + t.Sum["bytes_fed"]
}
func (t totals) reqs() float64 {
	return t.Sum["req_media"] + t.Sum["req_web"] + t.Sum["req_fed"] + t.Sum["req_stream"]
}
func (t totals) jobs() float64 { return t.Sum["jobs_total"] }

// hasNet and hasJobs say whether there is any number to show, as opposed to a zero.
func (t totals) hasNet() bool  { return t.LokiSecs > 0 }
func (t totals) hasJobs() bool { _, ok := t.Sum["jobs_total"]; return ok }

// avgMbps is the average speed over the time the edge logs covered.
func (t totals) avgMbps() float64 {
	if t.LokiSecs == 0 {
		return 0
	}
	return t.bytes() * 8 / t.LokiSecs / 1e6
}

// peakMbps is the average speed inside the busiest 10-minute bucket.
func (t totals) peakMbps() float64 { return t.PeakBytes * 8 / bucketSize.Seconds() / 1e6 }

// hitPct is the share of media requests served from the cache, 0-100 (-1 = no media requests).
func (t totals) hitPct() float64 {
	if t.Sum["req_media"] == 0 {
		return -1
	}
	return 100 * t.Sum["media_hit"] / t.Sum["req_media"]
}

// addDay adds one day of the daily summary.
func (t *totals) addDay(m map[string]float64) {
	for k, v := range m {
		switch {
		case k == dNetSecs:
			t.LokiSecs += v
		case k == dPeakBytes:
			if v > t.PeakBytes {
				t.PeakBytes, t.PeakAt = v, time.Unix(int64(m[dPeakAt]), 0)
			}
		case k == dLiveMax:
			if v > t.LiveMax {
				t.LiveMax, t.LiveAt = v, time.Unix(int64(m[dLiveAt]), 0)
			}
		case k == dPromSecs || k == dPeakAt || k == dLiveAt || len(k) > len(spacePfx) && k[:len(spacePfx)] == spacePfx:
		default:
			t.Sum[k] += v
		}
	}
}

// slot is one column of a chart: an hour, a day or a month.
type slot struct {
	At      time.Time // its local start
	Current bool      // the one still running
	totals
}

// The periods of the page, in the order of the switch.
const (
	pH = iota // today, by hour
	pW        // the last 7 days
	pM        // the last 30 days
	pY        // the last 12 months, the current one included
	nPeriods
)

type period struct {
	From  time.Time // local start
	Slots []slot
	totals
	Routes []rankedRoute
	Change float64 // bytes against the same stretch of the period before, e.g. 0.06 = 6% more
	HasCmp bool    // both stretches are covered, so Change means something
	Space  []spacePoint
}

// spacePoint is the space used at the end of a day (month view) or month (year view).
type spacePoint struct {
	At    time.Time
	Bytes float64 // 0 = not measured
}

type record struct {
	Value float64
	At    time.Time
}

// calDay is one square of the calendar.
type calDay struct {
	At    time.Time
	Has   bool
	Bytes float64
}

// view is everything the page shows, computed after each collection round. It holds numbers
// only; the page formats them per language.
type view struct {
	Ready     bool      // at least one bucket stored
	Through   time.Time // end of the newest bucket with data
	Since     time.Time // when the count began
	Today     time.Time // local midnight
	P         [nPeriods]period
	Live      float64
	HasLive   bool
	RecBytes  record // busiest day by bytes sent (At = local midnight)
	RecSpeed  record // busiest bucket, Mbit/s (At = bucket start)
	RecDeliv  record // busiest day by deliveries
	RecLive   record // most connections at a bucket end
	Calendar  []calDay
	Months    []slot    // calendar months with any number, newest first
	JobsUntil time.Time // the last day whose job total was imported (zero = none)
}

const (
	maxMonths  = 24   // lines of the month table
	minCovered = 0.95 // a comparison needs this much of both stretches
)

// buildView brings the daily summary up to date and adds the numbers up in the zone the page
// speaks in.
func buildView(st *store, loc *time.Location) (*view, error) {
	v := &view{}
	first, err := st.first()
	if err != nil || first.IsZero() {
		return v, err
	}
	last, err := st.last()
	if err != nil {
		return v, err
	}
	v.Ready, v.Since, v.Through = true, first.In(loc), last.Add(bucketSize)
	if err := st.rollup(loc, v.Through); err != nil {
		return v, err
	}
	end := v.Through.In(loc)
	today := localDay(end)
	if !end.After(today) { // the newest bucket ended exactly at midnight: "today" is the day that just ended
		today = today.AddDate(0, 0, -1)
	}
	v.Today = today
	daily, err := st.dailyAll()
	if err != nil {
		return v, err
	}
	dayOf := func(t time.Time) map[string]float64 { return daily[t.Format(dayFmt)] }

	if err := v.buildToday(st, loc, today); err != nil {
		return v, err
	}
	for _, d := range []struct{ p, n int }{{pW, 7}, {pM, 30}} {
		p := &v.P[d.p]
		p.From = today.AddDate(0, 0, 1-d.n)
		p.Sum = map[string]float64{}
		for i := 0; i < d.n; i++ {
			s := slot{At: p.From.AddDate(0, 0, i), Current: i == d.n-1, totals: totals{Sum: map[string]float64{}}}
			s.addDay(dayOf(s.At))
			p.addDay(dayOf(s.At))
			p.Slots = append(p.Slots, s)
			if d.p == pM {
				p.Space = append(p.Space, spacePoint{s.At, spaceOf(dayOf(s.At))})
			}
		}
	}
	month := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, loc)
	monthSlot := func(m time.Time, also *totals) (slot, float64, bool) {
		s := slot{At: m, Current: m.Equal(month), totals: totals{Sum: map[string]float64{}}}
		space, has := 0.0, false
		for d := m; d.Month() == m.Month() && !d.After(today); d = d.AddDate(0, 0, 1) {
			x := dayOf(d)
			has = has || len(x) > 0
			s.addDay(x)
			if also != nil {
				also.addDay(x)
			}
			if b := spaceOf(x); b > 0 {
				space = b
			}
		}
		return s, space, has
	}
	y := &v.P[pY]
	y.From, y.Sum = month.AddDate(0, -11, 0), map[string]float64{}
	for i := 0; i < 12; i++ {
		s, space, _ := monthSlot(y.From.AddDate(0, i, 0), &y.totals)
		y.Slots = append(y.Slots, s)
		y.Space = append(y.Space, spacePoint{s.At, space})
	}
	for i := 0; i < maxMonths; i++ {
		if s, _, has := monthSlot(month.AddDate(0, -i, 0), nil); has && (s.hasNet() || s.hasJobs()) {
			v.Months = append(v.Months, s)
		}
	}
	for d := today.AddDate(0, 0, -364); !d.After(today); d = d.AddDate(0, 0, 1) {
		t := totals{Sum: map[string]float64{}}
		t.addDay(dayOf(d))
		v.Calendar = append(v.Calendar, calDay{d, t.hasNet(), t.bytes()})
	}

	for i := range v.P {
		p := &v.P[i]
		sums, err := st.dailyRoutes(p.From, today)
		if err != nil {
			return v, err
		}
		p.Routes = rank(sums, topRoutes)
		if err := v.compare(st, i); err != nil {
			return v, err
		}
	}

	// Records, over all history.
	for d, m := range daily {
		date, perr := time.ParseInLocation(dayFmt, d, loc)
		if perr != nil {
			continue
		}
		t := totals{Sum: map[string]float64{}}
		t.addDay(m)
		best(&v.RecBytes, t.bytes(), date)
		best(&v.RecDeliv, t.Sum["jobs_delivery"], date)
		best(&v.RecSpeed, t.peakMbps(), t.PeakAt)
		best(&v.RecLive, t.LiveMax, t.LiveAt)
		if m[dNetSecs] > 0 && date.Before(localDay(v.Since)) { // days restored from an export
			v.Since = date
		}
	}
	if s, err := st.metaValue(metaJobsImported); err != nil {
		return v, err
	} else if s != "" {
		if v.JobsUntil, err = time.ParseInLocation(dayFmt, s, loc); err != nil {
			v.JobsUntil = time.Time{}
		}
	}
	return v, nil
}

// best keeps the larger value, and the earlier one of two equals.
func best(r *record, x float64, at time.Time) {
	if x > r.Value || (x == r.Value && x > 0 && at.Before(r.At)) {
		*r = record{x, at}
	}
}

func spaceOf(m map[string]float64) (sum float64) {
	for _, k := range spaceKeys {
		sum += m[spacePfx+k]
	}
	return sum
}

// buildToday reads today's buckets: the hours, the sums and the newest "connected now".
func (v *view) buildToday(st *store, loc *time.Location, today time.Time) error {
	samples, err := st.samples(today)
	if err != nil {
		return err
	}
	got, err := st.collectedSources(today)
	if err != nil {
		return err
	}
	p := &v.P[pH]
	p.From, p.Sum = today, map[string]float64{}
	hour := v.Through.Add(-time.Second).In(loc).Hour()
	for h := 0; h < 24; h++ {
		p.Slots = append(p.Slots, slot{At: time.Date(today.Year(), today.Month(), today.Day(), h, 0, 0, 0, loc),
			Current: h == hour, totals: totals{Sum: map[string]float64{}}})
	}
	tomorrow := today.AddDate(0, 0, 1)
	var newest int64 = -1
	for b, src := range got {
		if at := time.Unix(b, 0).In(loc); src["loki"] && at.Before(tomorrow) {
			p.LokiSecs += bucketSize.Seconds()
			p.Slots[at.Hour()].LokiSecs += bucketSize.Seconds()
		}
	}
	for b, m := range samples {
		at := time.Unix(b, 0).In(loc)
		if !at.Before(tomorrow) {
			continue
		}
		var bb float64
		for _, k := range bytesMetrics {
			bb += m[k]
		}
		for _, t := range []*totals{&p.totals, &p.Slots[at.Hour()].totals} {
			for k, x := range m {
				if !gauges[k] {
					t.Sum[k] += x
				}
			}
			if bb > t.PeakBytes || (bb > 0 && bb == t.PeakBytes && at.Before(t.PeakAt)) {
				t.PeakBytes, t.PeakAt = bb, at
			}
		}
		if x, ok := m["live"]; ok && got[b]["prometheus"] && b > newest {
			newest, v.Live, v.HasLive = b, x, true
		}
	}
	return nil
}

// compare sets how the bytes of a period stand against the same stretch before it: the period up
// to now, and the one before up to the same point. Both must be covered by the edge logs.
func (v *view) compare(st *store, i int) error {
	p := &v.P[i]
	back := func(t time.Time) time.Time { return t.AddDate(0, 0, -len(p.Slots)) }
	switch i {
	case pH:
		back = func(t time.Time) time.Time { return t.AddDate(0, 0, -1) }
	case pY:
		back = func(t time.Time) time.Time { return t.AddDate(-1, 0, 0) }
	}
	end := v.Through.In(p.From.Location())
	now, c1, err := st.bytesBetween(p.From, end)
	if err != nil {
		return err
	}
	before, c2, err := st.bytesBetween(back(p.From), back(end))
	if err != nil {
		return err
	}
	if before > 0 && c1 >= minCovered && c2 >= minCovered {
		p.Change, p.HasCmp = now/before-1, true
	}
	return nil
}
