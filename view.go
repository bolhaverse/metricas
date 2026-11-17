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
	Sum       map[string]float64 // metric -> sum over the period's buckets
	LokiSecs  float64            // seconds of the period the edge logs answered for (average speed)
	PeakBytes float64            // bytes in the busiest bucket
	PeakAt    time.Time          // start of that bucket
}

func (t totals) bytes() float64 {
	return t.Sum["bytes_media"] + t.Sum["bytes_web"] + t.Sum["bytes_fed"]
}
func (t totals) reqs() float64 {
	return t.Sum["req_media"] + t.Sum["req_web"] + t.Sum["req_fed"] + t.Sum["req_stream"]
}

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

type day struct {
	Date time.Time // local midnight
	Has  bool      // any bucket stored for this day (days before the history began have none)
	totals
}

type record struct {
	Value float64
	At    time.Time
}

// view is everything the page shows, computed after each collection round. It holds numbers
// only; the page formats them per language.
type view struct {
	Ready    bool      // at least one bucket stored
	Through  time.Time // end of the newest bucket with data
	Since    time.Time // start of the oldest bucket
	Today    totals
	Week     totals // the last 7 local days, today included
	Days     []day  // those 7 days, oldest first
	Live     float64
	HasLive  bool
	RecBytes record // busiest day by bytes sent (At = local midnight)
	RecSpeed record // busiest bucket, Mbit/s (At = bucket start)
	RecDeliv record // busiest day by deliveries
	RecLive  record // most connections at a bucket end
	// the busiest route shapes today and in the last 7 days (empty when not collected)
	RoutesToday, RoutesWeek []rankedRoute
}

// buildView reads the store and adds the numbers up in the zone the page speaks in.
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
	v.Ready, v.Since, v.Through = true, first, last.Add(bucketSize)

	end := v.Through.In(loc)
	today := time.Date(end.Year(), end.Month(), end.Day(), 0, 0, 0, 0, loc)
	if !end.After(today) { // the newest bucket ended exactly at midnight: "today" is the day that just ended
		today = today.AddDate(0, 0, -1)
	}
	weekStart := today.AddDate(0, 0, -6)
	samples, err := st.samples(weekStart)
	if err != nil {
		return v, err
	}
	got, err := st.collectedSources(weekStart)
	if err != nil {
		return v, err
	}
	for i := 0; i < 7; i++ {
		v.Days = append(v.Days, day{Date: weekStart.AddDate(0, 0, i), totals: totals{Sum: map[string]float64{}}})
	}
	v.Today = totals{Sum: map[string]float64{}}
	v.Week = totals{Sum: map[string]float64{}}
	var latestLive int64 = -1
	for b, m := range samples {
		start := time.Unix(b, 0).In(loc)
		lt := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, loc)
		idx := int(lt.Sub(weekStart).Hours()/24 + 0.5) // DST-safe: days are 23-25h
		if idx < 0 || idx > 6 {
			continue
		}
		v.Days[idx].Has = true
		targets := []*totals{&v.Days[idx].totals, &v.Week}
		if idx == 6 {
			targets = append(targets, &v.Today)
		}
		var bb float64
		for _, k := range bytesMetrics {
			bb += m[k]
		}
		for _, t := range targets {
			for k, x := range m {
				if !gauges[k] {
					t.Sum[k] += x
				}
			}
			if got[b]["loki"] {
				t.LokiSecs += bucketSize.Seconds()
			}
			if bb > t.PeakBytes {
				t.PeakBytes, t.PeakAt = bb, time.Unix(b, 0)
			}
		}
		if x, ok := m["live"]; ok && got[b]["prometheus"] && b > latestLive {
			latestLive, v.Live, v.HasLive = b, x, true
		}
	}

	far := today.AddDate(0, 0, 2) // past the newest bucket
	for _, r := range []struct {
		from time.Time
		dst  *[]rankedRoute
	}{{today, &v.RoutesToday}, {weekStart, &v.RoutesWeek}} {
		sums, err := st.routeSums(r.from, far)
		if err != nil {
			return v, err
		}
		*r.dst = rank(sums, topRoutes)
	}

	// Records, over all history.
	daily, err := st.dailyTotals(loc, append(append([]string{}, bytesMetrics...), "jobs_delivery"))
	if err != nil {
		return v, err
	}
	for d, m := range daily {
		date, perr := time.ParseInLocation("2006-01-02", d, loc)
		if perr != nil {
			continue
		}
		var b float64
		for _, k := range bytesMetrics {
			b += m[k]
		}
		if b > v.RecBytes.Value || (b == v.RecBytes.Value && b > 0 && date.Before(v.RecBytes.At)) {
			v.RecBytes = record{b, date}
		}
		if x := m["jobs_delivery"]; x > v.RecDeliv.Value || (x == v.RecDeliv.Value && x > 0 && date.Before(v.RecDeliv.At)) {
			v.RecDeliv = record{x, date}
		}
	}
	pb, pt, err := st.maxBucketSum(bytesMetrics)
	if err != nil {
		return v, err
	}
	v.RecSpeed = record{pb * 8 / bucketSize.Seconds() / 1e6, pt}
	lv, lt, err := st.maxBucketSum([]string{"live"})
	if err != nil {
		return v, err
	}
	v.RecLive = record{lv, lt}
	return v, nil
}
