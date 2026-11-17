package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed queries.json
var defaultQueries []byte

// The metrics the page knows. A query file must define every one of them, no more.
var metricKeys = []string{
	"bytes_media", "req_media", "media_hit",
	"bytes_web", "req_web", "bytes_fed", "req_fed", "req_stream",
	"jobs_total", "jobs_delivery", "jobs_received", "jobs_push", "jobs_links", "jobs_mail",
	"live",
}

// optionalKeys may be left out of a query file; the part of the page they feed is then hidden.
// top_paths is not a number but a ranking (one series per route shape), collected on its own
// so that a failure there never holds back the numbers above.
var optionalKeys = map[string]bool{"top_paths": true}

// gauges are read as they are at the end of the bucket; every other metric is a count for the
// bucket, summed into days and weeks.
var gauges = map[string]bool{"live": true}

type query struct {
	Source string `json:"source"` // loki | prometheus
	Query  string `json:"query"`
}

// loadQueries reads METRICAS_QUERIES when set, the built-in bolha.us queries otherwise.
func loadQueries(path string) (map[string]query, error) {
	raw := defaultQueries
	if path != "" {
		b, err := os.ReadFile(path) // #nosec G304 -- path is the operator's own config (METRICAS_QUERIES)
		if err != nil {
			return nil, fmt.Errorf("METRICAS_QUERIES: %v", err)
		}
		raw = b
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(raw, &all); err != nil {
		return nil, fmt.Errorf("queries: %v", err)
	}
	known := map[string]bool{}
	for _, k := range metricKeys {
		known[k] = true
	}
	out := map[string]query{}
	for k, v := range all {
		if strings.HasPrefix(k, "_") { // comments
			continue
		}
		if !known[k] && !optionalKeys[k] {
			return nil, fmt.Errorf("queries: unknown metric %q", k)
		}
		var q query
		if err := json.Unmarshal(v, &q); err != nil {
			return nil, fmt.Errorf("queries: %s: %v", k, err)
		}
		if q.Source != "loki" && q.Source != "prometheus" {
			return nil, fmt.Errorf("queries: %s: source must be loki or prometheus, got %q", k, q.Source)
		}
		if strings.TrimSpace(q.Query) == "" {
			return nil, fmt.Errorf("queries: %s: empty query", k)
		}
		out[k] = q
	}
	var missing []string
	for _, k := range metricKeys {
		if _, ok := out[k]; !ok {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, fmt.Errorf("queries: missing %s", strings.Join(missing, ", "))
	}
	return out, nil
}

const maxValue = 1e15

// querier runs one instant query at time t and returns its single number. An empty result is
// 0 (nothing happened in the bucket); a failure is an error and the bucket is retried later.
type querier interface {
	instant(ctx context.Context, q string, t time.Time) (float64, error)
}

// promAPI talks to the query API shared by Prometheus and Loki: GET <base><path>?query=&time=,
// answering {"status":"success","data":{"resultType":"vector","result":[{"value":[ts,"v"]}]}}.
type promAPI struct {
	base   string // e.g. http://loki.loki.svc:3100
	path   string // /api/v1/query (Prometheus) or /loki/api/v1/query (Loki)
	client *http.Client
}

func newPromAPI(base, path string) *promAPI {
	return &promAPI{base: strings.TrimRight(base, "/"), path: path, client: &http.Client{
		Timeout: 30 * time.Second,
		// never follow a redirect: an upstream that answers with one is broken or hostile
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (p *promAPI) instant(ctx context.Context, q string, t time.Time) (float64, error) {
	v := url.Values{}
	v.Set("query", q)
	v.Set("time", strconv.FormatInt(t.Unix(), 10))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+p.path+"?"+v.Encode(), nil)
	if err != nil {
		return 0, err
	}
	res, err := p.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return 0, err
	}
	if res.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("%s: HTTP %d: %.200q", p.path, res.StatusCode, body)
	}
	return parseVector(body)
}

// labeled runs an instant query whose answer is one series per value of `label` and returns
// label value -> number (the top routes). The same limits as instant apply to every sample.
func (p *promAPI) labeled(ctx context.Context, q, label string, t time.Time) (map[string]float64, error) {
	v := url.Values{}
	v.Set("query", q)
	v.Set("time", strconv.FormatInt(t.Unix(), 10))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.base+p.path+"?"+v.Encode(), nil)
	if err != nil {
		return nil, err
	}
	res, err := p.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d: %.200q", p.path, res.StatusCode, body)
	}
	return parseLabeled(body, label)
}

// maxSeries bounds how many series one labeled answer may bring: a topk(...) asks for far fewer.
const maxSeries = 200

func parseLabeled(body []byte, label string) (map[string]float64, error) {
	var r struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  []json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("bad answer: %v", err)
	}
	if r.Status != "success" {
		return nil, fmt.Errorf("query failed: %.200q", r.Error)
	}
	if r.Data.ResultType != "vector" {
		return nil, fmt.Errorf("want a vector, got %q", r.Data.ResultType)
	}
	if len(r.Data.Result) > maxSeries {
		return nil, fmt.Errorf("too many series (%d)", len(r.Data.Result))
	}
	out := map[string]float64{}
	for _, x := range r.Data.Result {
		if len(x.Value) != 2 {
			return nil, errors.New("bad sample")
		}
		var s string
		if err := json.Unmarshal(x.Value[1], &s); err != nil {
			return nil, fmt.Errorf("bad sample: %v", err)
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > maxValue {
			return nil, fmt.Errorf("bad sample %q", s)
		}
		out[x.Metric[label]] += f
	}
	return out, nil
}

func parseVector(body []byte) (float64, error) {
	var r struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Value []json.RawMessage `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return 0, fmt.Errorf("bad answer: %v", err)
	}
	if r.Status != "success" {
		return 0, fmt.Errorf("query failed: %.200q", r.Error)
	}
	if r.Data.ResultType != "vector" {
		return 0, fmt.Errorf("want a vector, got %q", r.Data.ResultType)
	}
	if len(r.Data.Result) == 0 {
		return 0, nil
	}
	if len(r.Data.Result) > 1 {
		return 0, errors.New("want one series, got several: wrap the query in sum(...)")
	}
	val := r.Data.Result[0].Value
	if len(val) != 2 {
		return 0, errors.New("bad sample")
	}
	var s string
	if err := json.Unmarshal(val[1], &s); err != nil {
		return 0, fmt.Errorf("bad sample: %v", err)
	}
	f, err := strconv.ParseFloat(s, 64)
	// maxValue bounds what one bucket can add: far above any real count or byte total, so a
	// hostile or broken upstream cannot push the sums (and the records, kept forever) to +Inf.
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) || math.Abs(f) > maxValue {
		return 0, fmt.Errorf("bad sample %q", s)
	}
	return f, nil
}
