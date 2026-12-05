package main

import (
	"context"
	"errors"
	"html/template"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testStore(t *testing.T) *store {
	t.Helper()
	st, err := openStore(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func sp(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Sao_Paulo")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// The built-in queries cover every metric; a file must too, and nothing else.
func TestQueries(t *testing.T) {
	q, err := loadQueries("")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range metricKeys {
		if q[k].Query == "" {
			t.Errorf("no query for %s", k)
		}
	}
	dir := t.TempDir()
	for name, body := range map[string]string{
		"missing": `{"live": {"source": "prometheus", "query": "1"}}`,
		"unknown": `{"nope": {"source": "loki", "query": "1"}}`,
		"source":  strings.Replace(string(defaultQueries), `"source": "loki"`, `"source": "influx"`, 1),
		"broken":  `{`,
	} {
		p := filepath.Join(dir, name+".json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadQueries(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := loadQueries(filepath.Join(dir, "absent.json")); err == nil {
		t.Error("absent file accepted")
	}
}

func TestParseVector(t *testing.T) {
	for body, want := range map[string]float64{
		`{"status":"success","data":{"resultType":"vector","result":[]}}`:                              0,
		`{"status":"success","data":{"resultType":"vector","result":[{"value":[1700000000,"42.5"]}]}}`: 42.5,
	} {
		if got, err := parseVector([]byte(body)); err != nil || got != want {
			t.Errorf("%s = %v, %v; want %v", body, got, err, want)
		}
	}
	for _, body := range []string{
		`{"status":"error","error":"parse error"}`,
		`{"status":"success","data":{"resultType":"vector","result":[{"value":[1,"1"]},{"value":[1,"2"]}]}}`,
		`{"status":"success","data":{"resultType":"vector","result":[{"value":[1,"NaN"]}]}}`,
		`{"status":"success","data":{"resultType":"matrix","result":[]}}`,
		`{"status":"success","data":{"resultType":"scalar","result":[1700000000,"7"]}}`,
		`{"status":"success","data":{"resultType":"vector","result":[{"value":[1,"1e308"]}]}}`, // would push the sums to +Inf
		`not json`,
	} {
		if _, err := parseVector([]byte(body)); err == nil {
			t.Errorf("%s accepted", body)
		}
	}
}

// The client sends the query and the bucket end as time=, and treats a non-200 as a failure.
func TestPromAPI(t *testing.T) {
	var gotPath, gotQuery, gotTime string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery, gotTime = r.URL.Path, r.URL.Query().Get("query"), r.URL.Query().Get("time")
		if gotQuery == "fail" {
			http.Error(w, "nope", http.StatusBadRequest)
			return
		}
		w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"value":[1,"3"]}]}}`))
	}))
	defer ts.Close()
	p := newPromAPI(ts.URL+"/", "/loki/api/v1/query")
	at := time.Unix(1700000400, 0)
	v, err := p.instant(context.Background(), `sum(x)`, at)
	if err != nil || v != 3 || gotPath != "/loki/api/v1/query" || gotQuery != "sum(x)" || gotTime != "1700000400" {
		t.Fatalf("v=%v err=%v path=%s query=%s time=%s", v, err, gotPath, gotQuery, gotTime)
	}
	if _, err := p.instant(context.Background(), "fail", at); err == nil {
		t.Fatal("HTTP 400 accepted")
	}
}

// fakeSource answers every query with fn(query, time), counting calls.
type fakeSource struct {
	mu    sync.Mutex
	calls int
	fn    func(q string, at time.Time) (float64, error)
}

func (f *fakeSource) instant(_ context.Context, q string, at time.Time) (float64, error) {
	f.mu.Lock()
	f.calls++
	f.mu.Unlock()
	return f.fn(q, at)
}

func TestLatestBucket(t *testing.T) {
	now := time.Date(2026, 11, 16, 10, 11, 0, 0, time.UTC) // 10:00-10:10 not settled until 10:12
	if got := latestBucket(now); !got.Equal(time.Date(2026, 11, 16, 9, 50, 0, 0, time.UTC)) {
		t.Fatal(got)
	}
	now = now.Add(2 * time.Minute)
	if got := latestBucket(now); !got.Equal(time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)) {
		t.Fatal(got)
	}
}

func TestCollector(t *testing.T) {
	st := testStore(t)
	q, _ := loadQueries("")
	now := time.Date(2026, 11, 16, 10, 13, 0, 0, time.UTC)
	loki := &fakeSource{fn: func(string, time.Time) (float64, error) { return 100, nil }}
	promDown := true
	prom := &fakeSource{fn: func(qs string, _ time.Time) (float64, error) {
		if promDown {
			return 0, errors.New("down")
		}
		if strings.Contains(qs, "offset 10m") {
			return -5, nil // a counter reset must count as nothing, not minus
		}
		return 2, nil
	}}
	c := &collector{st: st, queries: q, sources: map[string]querier{"loki": loki, "prometheus": prom},
		maxGap: 48 * time.Hour, now: func() time.Time { return now }}

	// Empty store: only the latest bucket, and a down source is not marked as collected.
	if !c.round(context.Background()) {
		t.Fatal("nothing stored")
	}
	b := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	if ok, _ := st.has(b, "loki"); !ok {
		t.Fatal("loki bucket missing")
	}
	if ok, _ := st.has(b, "prometheus"); ok {
		t.Fatal("a failed source must not be marked collected")
	}
	if prom.calls != 1 {
		t.Fatalf("a failing source should stop at its first error, got %d calls", prom.calls)
	}

	// 30 minutes later the source is back: three new buckets for loki, four for prometheus.
	promDown = false
	now = now.Add(30 * time.Minute)
	loki.calls = 0
	c.round(context.Background())
	nLoki := 0
	for _, k := range metricKeys {
		if q[k].Source == "loki" {
			nLoki++
		}
	}
	if loki.calls != 3*nLoki {
		t.Fatalf("loki calls = %d, want %d", loki.calls, 3*nLoki)
	}
	for _, bb := range []time.Time{b, b.Add(30 * time.Minute)} {
		if ok, _ := st.has(bb, "prometheus"); !ok {
			t.Fatalf("prometheus bucket %s missing", bb)
		}
	}
	s, _ := st.samples(b)
	if s[b.Unix()]["jobs_total"] != 0 || s[b.Unix()]["jobs_delivery"] != 2 || s[b.Unix()]["bytes_media"] != 100 {
		t.Fatalf("values: %v", s[b.Unix()])
	}
	// Nothing new: no calls.
	loki.calls = 0
	if c.round(context.Background()) || loki.calls != 0 {
		t.Fatal("a round with nothing due must not query")
	}
}

// add stores one bucket for both sources with the given values.
func add(t *testing.T, st *store, at time.Time, vals map[string]float64) {
	t.Helper()
	lk, pr := map[string]float64{}, map[string]float64{}
	for k, v := range vals {
		if strings.HasPrefix(k, "jobs") || k == "live" {
			pr[k] = v
		} else {
			lk[k] = v
		}
	}
	if err := st.save(at, "loki", lk, at); err != nil {
		t.Fatal(err)
	}
	if err := st.save(at, "prometheus", pr, at); err != nil {
		t.Fatal(err)
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9*math.Max(1, math.Abs(b)) }

func TestBuildView(t *testing.T) {
	loc := sp(t)
	st := testStore(t)
	// "today" = 16/11 in São Paulo; 00:00 local = 03:00 UTC.
	today := time.Date(2026, 11, 16, 0, 0, 0, 0, loc)
	add(t, st, today.Add(10*time.Hour), map[string]float64{"bytes_media": 600e6, "bytes_web": 100e6, "req_media": 10, "media_hit": 8, "jobs_total": 50, "live": 7})
	add(t, st, today.Add(11*time.Hour), map[string]float64{"bytes_media": 60e6, "req_web": 5, "jobs_total": 30, "live": 9})
	add(t, st, today.Add(-2*time.Hour), map[string]float64{"bytes_media": 900e6, "jobs_delivery": 40}) // yesterday 22:00
	add(t, st, today.AddDate(0, 0, -9), map[string]float64{"bytes_media": 5e9, "jobs_delivery": 1})    // out of the week

	v, err := buildView(st, loc)
	if err != nil || !v.Ready {
		t.Fatal(v, err)
	}
	if got := v.P[pH].bytes(); got != 760e6 {
		t.Errorf("today bytes = %v", got)
	}
	if got := v.P[pW].bytes(); got != 1660e6 {
		t.Errorf("week bytes = %v", got)
	}
	if v.P[pH].Sum["jobs_total"] != 80 || v.P[pH].reqs() != 15 {
		t.Errorf("today: %v", v.P[pH].Sum)
	}
	if v.P[pH].LokiSecs != 1200 {
		t.Errorf("loki seconds = %v", v.P[pH].LokiSecs)
	}
	if h := v.P[pH].hitPct(); h != 80 {
		t.Errorf("hit = %v", h)
	}
	if v.P[pH].PeakBytes != 700e6 || !v.P[pH].PeakAt.Equal(today.Add(10*time.Hour)) {
		t.Errorf("peak %v at %v", v.P[pH].PeakBytes, v.P[pH].PeakAt)
	}
	if !v.HasLive || v.Live != 9 {
		t.Errorf("live = %v", v.Live)
	}
	if d := v.P[pW].Slots; len(d) != 7 || !d[6].At.Equal(today) || d[5].bytes() != 900e6 || d[0].hasNet() || !d[5].hasNet() {
		t.Errorf("days: %+v", d)
	}
	if v.RecBytes.Value != 5e9 || v.RecDeliv.Value != 40 || v.RecLive.Value != 9 {
		t.Errorf("records: %+v %+v %+v", v.RecBytes, v.RecDeliv, v.RecLive)
	}
	if want := 5e9 * 8 / 600 / 1e6; !near(v.RecSpeed.Value, want) {
		t.Errorf("record speed = %v, want %v", v.RecSpeed.Value, want)
	}
	// avg speed today = 760 MB over 20 min
	if want := 760e6 * 8 / 1200 / 1e6; !near(v.P[pH].avgMbps(), want) {
		t.Errorf("avg = %v want %v", v.P[pH].avgMbps(), want)
	}
}

func TestFormat(t *testing.T) {
	for _, c := range []struct {
		got, want string
	}{
		{fmtCount(812, "pt").String(), "812"},
		{fmtCount(9800, "pt").String(), "9,8 mil"},
		{fmtCount(66000, "pt").String(), "66 mil"},
		{fmtCount(812400, "pt").String(), "812 mil"},
		{fmtCount(2.4e6, "pt").String(), "2,4 mi"},
		{fmtCount(2.4e6, "en").String(), "2.4 M"},
		{fmtCount(9800, "en").String(), "9.8 K"},
		{fmtBytes(31.44e9, "pt").String(), "31,4 GB"},
		{fmtBytes(205.9e9, "en").String(), "206 GB"},
		{fmtBytes(650e6, "pt").String(), "650 MB"},
		{fmtMbps(2.94, "pt").String(), "2,9 Mbit/s"},
		{fmtMbps(312.4, "en").String(), "312 Mbit/s"},
		{decimal(1284, 0, "pt"), "1.284"},
		{decimal(1284, 0, "en"), "1,284"},
		{decimal(1234567.26, 1, "pt"), "1.234.567,3"},
		{dayLabel(time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC), "pt"), "seg 16"},
		{dateLabel(time.Date(2026, 11, 16, 0, 0, 0, 0, time.UTC), "en"), "Mon 11/16/2026"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func pageServer(t *testing.T, st *store, now time.Time) *httptest.Server {
	t.Helper()
	tmpl, err := template.ParseFS(templateFS, "templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	s := newServer(config{listen: ":0", lang: "pt", family: "bolha", name: "bolha.us", loc: sp(t),
		siblingURL: "https://numeros.bolha.us", siblingName: "numeros.bolha.us"}, tmpl)
	s.now = func() time.Time { return now }
	if st != nil {
		s.refresh(st)
	}
	ts := httptest.NewServer(s.routes())
	t.Cleanup(ts.Close)
	return ts
}

func TestIndexWithData(t *testing.T) {
	loc := sp(t)
	st := testStore(t)
	today := time.Date(2026, 11, 16, 0, 0, 0, 0, loc)
	add(t, st, today.Add(13*time.Hour+40*time.Minute), map[string]float64{
		"bytes_media": 27.1e9, "bytes_web": 3.6e9, "bytes_fed": 0.7e9, "req_media": 1.3e6, "media_hit": 1.1e6,
		"req_web": 640e3, "req_fed": 410e3, "req_stream": 48e3, "jobs_total": 812e3, "jobs_delivery": 512e3, "live": 1284,
	})
	now := today.Add(14 * time.Hour)
	ts := pageServer(t, st, now)
	_, pt := get(t, ts.URL+"/?lang=pt")
	for _, want := range []string{"O bolha.us <em>em movimento</em>", "31,4<small>GB</small>", "2,4<small>mi</small>",
		"812<small>mil</small>", "1.284", `id="p-y"`, "Mês a mês", "nov/2026 (em curso)", "seg 16/11/2026, até 13:50", "10/11 a 16/11", "dez/2025 a nov/2026", "A contagem começou em seg 16/11/2026", `class="q5"`, `<rect class="q0"`, "Fotos e vídeos", "27,1 GB · 86%", "85%", "Entregas para o fediverso",
		"512 mil", "atualizado às 13:50", "próxima às 14:02", `id="p-w"`, "numeros.bolha.us", "class=\"b h100\"", "Recordes"} {
		if !strings.Contains(pt, want) {
			t.Errorf("pt page lacks %q", want)
		}
	}
	if strings.Contains(pt, "atrasada") {
		t.Error("fresh numbers marked late")
	}
	if strings.Contains(pt, "Proteção") {
		t.Error("shield section without METRICAS_SHIELD_URL")
	}
	_, en := get(t, ts.URL+"/?lang=en")
	for _, want := range []string{"bolha.us <em>in motion</em>", "31.4<small>GB</small>", "2.4<small>M</small>", "1,284", "Deliveries to the fediverse"} {
		if !strings.Contains(en, want) {
			t.Errorf("en page lacks %q", want)
		}
	}
	for _, body := range []string{pt, en} {
		for _, bad := range []string{"style=", "<script", "onclick=", "{name}", "{t}", "{v}", "{p}", "{d}", "{a}", "{b}", "{w}", "{n}"} {
			if strings.Contains(body, bad) {
				t.Errorf("page has %q", bad)
			}
		}
	}
	// Two hours without a new bucket: the page says so.
	late := pageServer(t, st, now.Add(2*time.Hour))
	if _, body := get(t, late.URL+"/?lang=pt"); !strings.Contains(body, "atrasada") {
		t.Error("late numbers not flagged")
	}
}

func TestIndexEmpty(t *testing.T) {
	ts := pageServer(t, testStore(t), time.Now())
	res, body := get(t, ts.URL+"/?lang=pt")
	if res.StatusCode != 200 || !strings.Contains(body, "primeira contagem") || strings.Contains(body, `id="p-w"`) {
		t.Fatalf("%d %s", res.StatusCode, body)
	}
}

// Collecting a bucket again replaces its values instead of adding to them.
func TestStoreReplaces(t *testing.T) {
	st := testStore(t)
	b := time.Date(2026, 11, 16, 10, 0, 0, 0, time.UTC)
	for _, v := range []float64{5, 7} {
		if err := st.save(b, "loki", map[string]float64{"req_web": v}, b); err != nil {
			t.Fatal(err)
		}
	}
	s, _ := st.samples(b)
	if s[b.Unix()]["req_web"] != 7 {
		t.Fatal(s)
	}
	if first, _ := st.first(); !first.Equal(b) {
		t.Fatal(first)
	}
}

// A redirect from an upstream is an error, never followed.
func TestPromAPINoRedirect(t *testing.T) {
	followed := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer target.Close()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/internal", http.StatusFound)
	}))
	defer ts.Close()
	if _, err := newPromAPI(ts.URL, "/api/v1/query").instant(context.Background(), "x", time.Now()); err == nil || followed {
		t.Fatalf("err=%v followed=%v", err, followed)
	}
}

func TestShareBounded(t *testing.T) {
	inf := math.Inf(1)
	for _, c := range []struct {
		part, whole float64
		want        int
	}{{5, 10, 50}, {20, 10, 100}, {-1, 10, 0}, {inf, inf, 0}, {1, 0, 0}} {
		if got := share(c.part, c.whole); got != c.want {
			t.Errorf("share(%v,%v)=%d want %d", c.part, c.whole, got, c.want)
		}
	}
}

func TestHeadersAndStatus(t *testing.T) {
	loc := sp(t)
	st := testStore(t)
	b := time.Date(2026, 11, 16, 13, 0, 0, 0, loc)
	add(t, st, b, map[string]float64{"bytes_media": 1})
	fresh := pageServer(t, st, b.Add(15*time.Minute))
	res, _ := get(t, fresh.URL+"/")
	if v := res.Header.Get("Vary"); !strings.Contains(v, "Accept-Language") || !strings.Contains(v, "Cookie") {
		t.Errorf("Vary = %q", v)
	}
	if cc := res.Header.Get("Cache-Control"); !strings.Contains(cc, "private") {
		t.Errorf("Cache-Control = %q", cc)
	}
	if res, _ := get(t, fresh.URL+"/assets/"); res.StatusCode != http.StatusNotFound {
		t.Errorf("/assets/ listing: %d", res.StatusCode)
	}
	if res, body := get(t, fresh.URL+"/status"); res.StatusCode != 200 || strings.TrimSpace(body) != "ok" {
		t.Errorf("fresh status: %d %q", res.StatusCode, body)
	}
	stale := pageServer(t, st, b.Add(2*time.Hour))
	if res, body := get(t, stale.URL+"/status"); res.StatusCode != http.StatusServiceUnavailable || strings.TrimSpace(body) != "stale" {
		t.Errorf("stale status: %d %q", res.StatusCode, body)
	}
	empty := pageServer(t, testStore(t), b)
	if res, _ := get(t, empty.URL+"/status"); res.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("empty status: %d", res.StatusCode)
	}
}

// TestShieldLink: with METRICAS_SHIELD_URL the page ends with a link to escudo, in both languages.
func TestShieldLink(t *testing.T) {
	loc := sp(t)
	st := testStore(t)
	today := time.Date(2026, 11, 16, 0, 0, 0, 0, loc)
	add(t, st, today.Add(13*time.Hour+40*time.Minute), map[string]float64{"bytes_web": 3.6e9, "req_web": 640e3, "live": 12})
	tmpl, err := template.ParseFS(templateFS, "templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	s := newServer(config{listen: ":0", lang: "pt", family: "bolha", name: "bolha.us", loc: loc,
		shieldURL: "https://escudo.bolha.io", shieldName: "escudo.bolha.io"}, tmpl)
	s.now = func() time.Time { return today.Add(14 * time.Hour) }
	s.refresh(st)
	ts := httptest.NewServer(s.routes())
	defer ts.Close()
	link := `<a href="https://escudo.bolha.io">escudo.bolha.io</a>`
	for lang, want := range map[string]string{"pt": "barrou antes de chegar ao bolha.us", "en": "blocked before it reached bolha.us"} {
		if _, body := get(t, ts.URL+"/?lang="+lang); !strings.Contains(body, want) || !strings.Contains(body, link) {
			t.Errorf("%s: no link to escudo", lang)
		}
	}
}
