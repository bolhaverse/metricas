package main

import (
	"context"
	"log"
	"sort"
	"time"
)

const (
	bucketSize = 10 * time.Minute
	// settle is how long after a bucket ends we wait before reading it, so Loki has the last
	// log lines and Prometheus the last scrape.
	settle = 2 * time.Minute
)

// collector reads each closed 10-minute bucket once per source and stores it. A bucket a source
// failed to answer is tried again on the next round, as long as it is younger than maxGap; after
// a restart the same rule fills the hole. On an empty store it starts at the latest bucket: the
// history begins when the app is first deployed (or METRICAS_BACKFILL earlier).
type collector struct {
	st       *store
	queries  map[string]query
	sources  map[string]querier // "loki", "prometheus"
	routes   routeRanker        // the busiest routes (Loki); nil when top_paths is not configured
	maxGap   time.Duration
	backfill time.Duration // how far back to start on an empty store
	now      func() time.Time
	updated  func() // called after a round that stored something
}

// latestBucket is the start of the newest bucket that is closed and settled at `now`.
func latestBucket(now time.Time) time.Time {
	end := now.Add(-settle).Truncate(bucketSize)
	return end.Add(-bucketSize)
}

// round collects every due bucket and reports whether anything was stored.
func (c *collector) round(ctx context.Context) bool {
	now := c.now().UTC()
	latest := latestBucket(now)
	oldest := latest.Add(-c.maxGap)
	if first, err := c.st.first(); err != nil {
		log.Printf("collector: %v", err)
		return false
	} else if first.IsZero() {
		oldest = latest.Add(-c.backfill)
	} else if first.After(oldest) {
		oldest = first // never reach back before the history began
	}
	srcs := make([]string, 0, len(c.sources))
	for s := range c.sources {
		srcs = append(srcs, s)
	}
	sort.Strings(srcs)
	if c.routes != nil {
		srcs = append(srcs, routeSource) // last: the numbers of a bucket come first
	}
	stored := false
	failed := map[string]bool{} // a source that failed once is left for the next round
	for b := oldest; !b.After(latest); b = b.Add(bucketSize) {
		for _, src := range srcs {
			if ctx.Err() != nil {
				return stored
			}
			if failed[src] {
				continue
			}
			done, err := c.st.has(b, src)
			if err != nil {
				log.Printf("collector: %v", err)
				return stored
			}
			if done {
				continue
			}
			collect := c.collect
			if src == routeSource {
				collect = func(ctx context.Context, b time.Time, _ string) error { return c.collectRoutes(ctx, b) }
			}
			if err := collect(ctx, b, src); err != nil {
				log.Printf("collector: %s %s: %v", src, b.Format(time.RFC3339), err)
				failed[src] = true // retried next round; a down source costs one timeout per round
				continue
			}
			stored = true
		}
	}
	return stored
}

// collect runs every query of one source for one bucket and stores them together, or nothing.
func (c *collector) collect(ctx context.Context, bucket time.Time, src string) error {
	end := bucket.Add(bucketSize)
	values := map[string]float64{}
	for _, k := range metricKeys {
		q := c.queries[k]
		if q.Source != src {
			continue
		}
		qctx, cancel := context.WithTimeout(ctx, 40*time.Second)
		v, err := c.sources[src].instant(qctx, q.Query, end)
		cancel()
		if err != nil {
			return err
		}
		if v < 0 { // a counter reset (Redis flushed, series restarted): count nothing, not minus
			v = 0
		}
		values[k] = v
	}
	return c.st.save(bucket, src, values, c.now())
}

// run collects now and then shortly after every bucket boundary, until ctx ends.
func (c *collector) run(ctx context.Context) {
	for {
		if c.round(ctx) && c.updated != nil {
			c.updated()
		}
		now := c.now()
		next := now.Truncate(bucketSize).Add(bucketSize + settle + 5*time.Second)
		t := time.NewTimer(next.Sub(now))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
	}
}
