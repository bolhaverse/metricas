package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Only known route shapes reach the page; anything a visitor can make up is dropped.
func TestRouteShape(t *testing.T) {
	keep := map[string]string{
		"/":                             "/",
		"/inbox":                        "/inbox",
		"/api/v1/statuses/:id/context":  "/api/v1/statuses/:id/context",
		"/api/v2/search?q=x":            "/api/v2/search",
		"/ap/users/:user/statuses/:id":  "/ap/users/:user/statuses/:id",
		"/users/:user/":                 "/users/:user",
		"/@:user/:id":                   "/@:user/:id",
		"/.well-known/webfinger":        "/.well-known/webfinger",
		"/nodeinfo/:id.0":               "/nodeinfo/:id.0",
		"/tags/:tag":                    "/tags/:tag",
		"/api/v1/timelines/tag/anyword": "/api/v1/timelines/tag/:tag",
		"/api/v1/tags/badword/follow":   "/api/v1/tags/:tag/follow",
	}
	for in, want := range keep {
		if got, ok := routeShape(in); !ok || got != want {
			t.Errorf("%q: got %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{
		"", "/wp-login.php", "/api/v1/statuses/:id/<script>", "/api/v1/Insults_Here",
		"/users/gutocarvalho", "/@gutocarvalho", "/.within.website/x/cmd/anubis/static/js/worker/sha256.mjs",
		"/api/v1/" + strings.Repeat("a", 90), "/oauth/authorize/../../etc", "/api/v1/accounts/123",
	} {
		if got, ok := routeShape(in); ok {
			t.Errorf("%q kept as %q", in, got)
		}
	}
}

func TestParseLabeled(t *testing.T) {
	got, err := parseLabeled([]byte(`{"status":"success","data":{"resultType":"vector","result":[
		{"metric":{"p":"/inbox"},"value":[1,"10"]},{"metric":{"p":"/"},"value":[1,"2.5"]}]}}`), "p")
	if err != nil || got["/inbox"] != 10 || got["/"] != 2.5 {
		t.Fatal(got, err)
	}
	for _, bad := range []string{
		`{"status":"error","error":"x"}`,
		`{"status":"success","data":{"resultType":"matrix","result":[]}}`,
		`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"p":"/"},"value":[1,"NaN"]}]}}`,
		`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"p":"/"},"value":[1,"-1"]}]}}`,
		`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"p":"/"},"value":[1,"1e20"]}]}}`,
	} {
		if _, err := parseLabeled([]byte(bad), "p"); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	many := `{"status":"success","data":{"resultType":"vector","result":[` + strings.Repeat(`{"metric":{"p":"/"},"value":[1,"1"]},`, maxSeries) + `{"metric":{"p":"/"},"value":[1,"1"]}]}}`
	if _, err := parseLabeled([]byte(many), "p"); err == nil {
		t.Error("accepted more than maxSeries series")
	}
}

type fakeRanker struct {
	fn func() (map[string]float64, error)
}

func (f *fakeRanker) labeled(context.Context, string, string, time.Time) (map[string]float64, error) {
	return f.fn()
}

// The ranking is collected on its own: when it fails the numbers are still stored, and when it
// works only clean shapes are kept and summed per period.
func TestCollectRoutes(t *testing.T) {
	st := testStore(t)
	q, err := loadQueries("")
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := q["top_paths"]; !ok {
		t.Fatal("built-in queries lack top_paths")
	}
	now := time.Date(2026, 11, 16, 10, 13, 0, 0, time.UTC)
	ok := &fakeSource{fn: func(string, time.Time) (float64, error) { return 1, nil }}
	down := true
	rk := &fakeRanker{fn: func() (map[string]float64, error) {
		if down {
			return nil, errors.New("down")
		}
		return map[string]float64{"/inbox": 30, "/api/v1/statuses/:id": 20, "/wp-login.php": 99, "/users/:user/": 5}, nil
	}}
	c := &collector{st: st, queries: q, sources: map[string]querier{"loki": ok, "prometheus": ok}, routes: rk,
		maxGap: 48 * time.Hour, now: func() time.Time { return now }}
	if !c.round(context.Background()) {
		t.Fatal("a failing ranking held back the numbers")
	}
	b := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	if has, _ := st.has(b, routeSource); has {
		t.Fatal("a failed ranking was marked collected")
	}
	down = false
	c.round(context.Background())
	if has, _ := st.has(b, routeSource); !has {
		t.Fatal("ranking not retried")
	}
	v, err := buildView(st, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	want := []rankedRoute{{"/inbox", 30}, {"/api/v1/statuses/:id", 20}, {"/users/:user", 5}}
	if len(v.P[pH].Routes) != 3 || len(v.P[pY].Routes) != 3 {
		t.Fatalf("%+v", v.P[pH].Routes)
	}
	for i, r := range want {
		if v.P[pH].Routes[i] != r {
			t.Fatalf("got %+v, want %+v", v.P[pH].Routes, want)
		}
	}
	// the "routes" mark is not a source of numbers: the speed still counts loki's time only
	if v.P[pH].LokiSecs != bucketSize.Seconds() {
		t.Fatal(v.P[pH].LokiSecs)
	}

	// Rankings older than routeKeep are dropped when a new one is saved.
	old := b.Add(-9 * 24 * time.Hour)
	if err := st.saveRoutes(old, map[string]float64{"/": 1}, now, now.Add(-routeKeep)); err != nil {
		t.Fatal(err)
	}
	if err := st.saveRoutes(b, map[string]float64{"/": 1}, now, now.Add(-routeKeep)); err != nil {
		t.Fatal(err)
	}
	sums, _ := st.routeSums(old, old.Add(bucketSize))
	if len(sums) != 0 {
		t.Fatal("old ranking kept", sums)
	}
}

// top_paths is optional: a query file without it still loads, and the ranking is then off.
func TestTopPathsOptional(t *testing.T) {
	var all map[string]json.RawMessage
	if err := json.Unmarshal(defaultQueries, &all); err != nil {
		t.Fatal(err)
	}
	delete(all, "top_paths")
	b, _ := json.Marshal(all)
	f := filepath.Join(t.TempDir(), "q.json")
	if err := os.WriteFile(f, b, 0o600); err != nil {
		t.Fatal(err)
	}
	q, err := loadQueries(f)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := q["top_paths"]; ok {
		t.Fatal("top_paths appeared")
	}
}

func TestSpace(t *testing.T) {
	items, err := parseSpace([]byte(`{"space":[{"key":"redis","bytes":130968280},{"key":"postgresql","bytes":104204654259},{"key":"weird","bytes":5},{"key":"media","bytes":535334605497}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 || items[0].Key != "postgresql" || items[1].Key != "redis" || items[2].Key != "media" {
		t.Fatalf("%+v", items)
	}
	for _, bad := range []string{`{}`, `{"space":[{"key":"redis","bytes":-1}]}`, `{"space":[{"key":"redis","bytes":1e18}]}`, `x`} {
		if _, err := parseSpace([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	// the same units as numeros: 104204654259 bytes is "97,0 GB" there
	if got := fmtBinary(104204654259, "pt").String(); got != "97,0 GB" {
		t.Fatal(got)
	}
	if got := fmtBinary(535334605497, "en").String(); got != "499 GB" {
		t.Fatal(got)
	}

	// A failed read keeps the last good answer; a redirect is not followed.
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status == http.StatusFound {
			http.Redirect(w, r, "http://169.254.169.254/", status)
			return
		}
		w.WriteHeader(status)
		w.Write([]byte(`{"space":[{"key":"search","bytes":10953064675}]}`))
	}))
	defer srv.Close()
	r := newSpaceReader(srv.URL)
	if r.items() != nil {
		t.Fatal("items before any read")
	}
	if err := r.read(context.Background()); err != nil || len(r.items()) != 1 {
		t.Fatal(err, r.items())
	}
	for _, s := range []int{http.StatusServiceUnavailable, http.StatusFound} {
		status = s
		if err := r.read(context.Background()); err == nil {
			t.Fatalf("HTTP %d accepted", s)
		}
		if len(r.items()) != 1 {
			t.Fatal("last answer lost")
		}
	}
	var nilReader *spaceReader
	if nilReader.items() != nil {
		t.Fatal("nil reader")
	}
}
