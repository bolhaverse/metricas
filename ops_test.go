package main

import (
	"bytes"
	"html/template"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// The probes, and the numbers: /metrics is never on the app's own port, and what its listener
// shows has routes and check names, never a path.
func TestProbesAndMetrics(t *testing.T) {
	tmpl, err := template.ParseFS(templateFS, "templates/*.html")
	if err != nil {
		t.Fatal(err)
	}
	st, err := openStore(filepath.Join(t.TempDir(), "m.db"))
	if err != nil {
		t.Fatal(err)
	}
	s := newServer(config{listen: ":0", lang: "en", family: "bolha"}, tmpl)
	m := s.newMetrics()
	m.Health(s.dbHealth(st))
	h := m.HTTP(s.routes())
	want := func(path string, code int) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != code {
			t.Errorf("%s: %d, want %d", path, rec.Code, code)
		}
	}
	want("/livez", 200)
	want("/readyz", 200)
	want("/healthz", 200)
	want("/metrics", 404)
	want("/no-such-page-xyz", 404)
	var b bytes.Buffer
	if err := m.Write(t.Context(), &b); err != nil {
		t.Fatal(err)
	}
	got := b.String()
	for _, w := range []string{
		`app_info{app="metricas"`,
		`http_requests_total{method="GET",route="/readyz",code="200"} 1`,
		`app_health_status{check="database"} 0`,
	} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %s in:\n%s", w, got)
		}
	}
	if strings.Contains(got, "no-such-page-xyz") {
		t.Error("a path reached the metrics")
	}
	_ = st.db.Close()
	want("/readyz", 200) // the pages come from memory
}
