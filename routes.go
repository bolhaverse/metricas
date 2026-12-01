package main

import (
	"context"
	"regexp"
	"sort"
	"strings"
	"time"
)

// The busiest routes: how many requests each route shape got. Only shapes are kept, with the
// account names and ids already replaced by :user, :tag and :id in the query, never a real
// address (docs/decisions/0003-top-routes.md). Anyone can send a request to a made-up address,
// so a shape is shown only when it matches one of these patterns; everything else is dropped.
var routePatterns = []*regexp.Regexp{
	regexp.MustCompile(`^/$`),
	regexp.MustCompile(`^/inbox$`),
	regexp.MustCompile(`^/actor$`),
	regexp.MustCompile(`^/api/v[12](/([a-z_]{1,40}|:id|:tag))+$`),
	regexp.MustCompile(`^(/ap)?/users/:user(/([a-z_]{1,40}|:id))*$`),
	regexp.MustCompile(`^/@:user(/:id)?$`),
	regexp.MustCompile(`^/tags/:tag$`),
	regexp.MustCompile(`^/\.well-known/(webfinger|nodeinfo|host-meta|oauth-authorization-server)$`),
	regexp.MustCompile(`^/nodeinfo/(2|:id)\.[01]$`), // the query turns "/2" into "/:id"
	regexp.MustCompile(`^/oauth/(authorize|token|revoke)$`),
	regexp.MustCompile(`^/(about|explore|privacy-policy|terms-of-service|auth/sign_in|auth/sign_up)$`),
}

// tagParam finds the API routes that take a hashtag name: any word answers 200 there, so the
// name must become :tag before the shape is checked (or a flood of requests could put it on the page).
var tagParam = regexp.MustCompile(`^(/api/v1/(timelines/tag|tags|featured_tags/suggestions/tag))/[^/]+`)

const (
	maxRouteLen = 80
	topRoutes   = 10
	// routeKeep is how long the per-bucket counts stay: the page shows today and the last 7
	// days, so 8 days is enough (daily.go keeps each day's busiest shapes for the longer periods).
	routeKeep = 8 * 24 * time.Hour
)

// routeShape cleans a shape from the query and says whether the page may show it.
func routeShape(p string) (string, bool) {
	if i := strings.IndexAny(p, "?#"); i >= 0 { // the query already drops these; never trust it
		p = p[:i]
	}
	if len(p) > 1 {
		p = strings.TrimRight(p, "/")
	}
	p = tagParam.ReplaceAllString(p, "$1/:tag")
	if p == "" || len(p) > maxRouteLen {
		return "", false
	}
	for _, re := range routePatterns {
		if re.MatchString(p) {
			return p, true
		}
	}
	return "", false
}

// routeRanker is the part of the Loki client the ranking needs (one series per route shape).
type routeRanker interface {
	labeled(ctx context.Context, q, label string, t time.Time) (map[string]float64, error)
}

// routeSource is the name the ranking is recorded under in `collected`. It is not a source of
// numbers: buildView looks only at "loki" and "prometheus" there.
const routeSource = "routes"

// collectRoutes reads the ranking of one bucket and stores it, or nothing.
func (c *collector) collectRoutes(ctx context.Context, bucket time.Time) error {
	qctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()
	got, err := c.routes.labeled(qctx, c.queries["top_paths"].Query, "p", bucket.Add(bucketSize))
	if err != nil {
		return err
	}
	clean := map[string]float64{}
	for p, n := range got {
		if shape, ok := routeShape(p); ok && n > 0 {
			clean[shape] += n
		}
	}
	return c.st.saveRoutes(bucket, clean, c.now(), c.now().Add(-routeKeep))
}

// rankedRoute is one line of the ranking.
type rankedRoute struct {
	Path string
	Hits float64
}

// rank sums the counts and keeps the busiest, ties by name so the order is stable.
func rank(sums map[string]float64, n int) []rankedRoute {
	out := make([]rankedRoute, 0, len(sums))
	for p, h := range sums {
		out = append(out, rankedRoute{p, h})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Hits != out[j].Hits {
			return out[i].Hits > out[j].Hits
		}
		return out[i].Path < out[j].Path
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}
