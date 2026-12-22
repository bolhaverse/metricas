// metricas shows how big a Mastodon instance is in traffic, requests and background work, as one
// public page in PT and EN. Every 10 minutes it reads the closed bucket from Prometheus and Loki,
// keeps the numbers in SQLite and rebuilds the page from there: visitors never trigger a query.
// See README.md.
package main

import (
	"context"
	"embed"
	"flag"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the distroless image has no zoneinfo

	"gitlab.gutocarvalho.net/open/base/goweb/logkit"
	"gitlab.gutocarvalho.net/open/base/goweb/metrics"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed assets
var assetFS embed.FS

// config holds every setting. All of them come from METRICAS_* environment variables
// (see .env.example); nothing is read from disk.
type config struct {
	listen      string // address to listen on, host:port; ":8080" listens on every address
	lang        string // language when the browser asks for neither pt nor en
	family      string // bolha (yellow) or gcn (red): the look, see VISUAL.md
	name        string // how the page names the instance ("bolha.us")
	db          string // SQLite file; on local disk, never NFS (docs/decisions/0002)
	prometheus  string // base URL of the Prometheus query API
	loki        string // base URL of the Loki query API
	queries     string // optional JSON file replacing the built-in queries
	loc         *time.Location
	siblingURL  string        // optional link to a sister page (numeros), shown in the header and footer
	siblingName string        // its name in the footer ("numeros.bolha.us")
	numerosURL  string        // optional numeros.json to read the space used from
	shieldURL   string        // optional page of what the WAF blocked (escudo), linked at the end of the page
	shieldName  string        // its host, the link text
	maxGap      time.Duration // how far back a missing bucket is still collected
	backfill    time.Duration // how far back to start on an empty database
	exportDir   string        // optional directory for a daily copy of the summary (another machine's disk)

	metrics metrics.Config // the /metrics listener; off when empty
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func loadConfig() (config, error) {
	c := config{
		listen:      env("METRICAS_LISTEN", ":8080"),
		lang:        env("METRICAS_LANG", "en"),
		family:      env("METRICAS_FAMILY", "bolha"),
		name:        env("METRICAS_NAME", "bolha.us"),
		db:          env("METRICAS_DB", "/data/metricas.db"),
		prometheus:  os.Getenv("METRICAS_PROMETHEUS_URL"),
		loki:        os.Getenv("METRICAS_LOKI_URL"),
		queries:     os.Getenv("METRICAS_QUERIES"),
		siblingURL:  os.Getenv("METRICAS_SIBLING_URL"),
		siblingName: os.Getenv("METRICAS_SIBLING_NAME"),
		numerosURL:  os.Getenv("METRICAS_NUMEROS_URL"),
		shieldURL:   os.Getenv("METRICAS_SHIELD_URL"),
		exportDir:   os.Getenv("METRICAS_EXPORT_DIR"),
	}
	tz, err := time.LoadLocation(env("METRICAS_TIMEZONE", "UTC"))
	if err != nil {
		return c, fmt.Errorf("METRICAS_TIMEZONE must be a zone like America/Sao_Paulo: %v", err)
	}
	c.loc = tz
	for _, d := range []struct {
		key string
		def string
		dst *time.Duration
	}{{"METRICAS_MAX_GAP", "48h", &c.maxGap}, {"METRICAS_BACKFILL", "0s", &c.backfill}} {
		v, err := time.ParseDuration(env(d.key, d.def))
		if err != nil || v < 0 || v > 14*24*time.Hour {
			return c, fmt.Errorf("%s must be a duration between 0 and 336h, got %q", d.key, os.Getenv(d.key))
		}
		*d.dst = v
	}
	for _, u := range []struct{ key, val string }{{"METRICAS_PROMETHEUS_URL", c.prometheus}, {"METRICAS_LOKI_URL", c.loki}} {
		if !strings.HasPrefix(u.val, "http://") && !strings.HasPrefix(u.val, "https://") {
			return c, fmt.Errorf("%s must be an http(s) URL, got %q", u.key, u.val)
		}
	}
	if c.numerosURL != "" && !strings.HasPrefix(c.numerosURL, "http://") && !strings.HasPrefix(c.numerosURL, "https://") {
		return c, fmt.Errorf("METRICAS_NUMEROS_URL must be an http(s) URL to numeros.json, got %q", c.numerosURL)
	}
	if c.siblingURL != "" && !strings.HasPrefix(c.siblingURL, "https://") {
		return c, fmt.Errorf("METRICAS_SIBLING_URL must be an https URL, got %q", c.siblingURL)
	}
	if c.shieldURL != "" {
		p, err := url.Parse(c.shieldURL)
		if err != nil || p.Scheme != "https" || p.Host == "" {
			return c, fmt.Errorf("METRICAS_SHIELD_URL must be an https URL, got %q", c.shieldURL)
		}
		c.shieldName = p.Host
	}
	if c.siblingName == "" {
		c.siblingName = strings.TrimPrefix(c.siblingURL, "https://")
	}
	if c.exportDir != "" && !filepath.IsAbs(c.exportDir) {
		return c, fmt.Errorf("METRICAS_EXPORT_DIR must be an absolute path, got %q", c.exportDir)
	}
	if c.family != "bolha" && c.family != "gcn" {
		return c, fmt.Errorf("METRICAS_FAMILY must be bolha or gcn, got %q", c.family)
	}
	if _, _, err := net.SplitHostPort(c.listen); err != nil {
		return c, fmt.Errorf("METRICAS_LISTEN must be host:port or :port, got %q", c.listen)
	}
	c.metrics.Listen = os.Getenv("METRICAS_METRICS_LISTEN")
	if c.metrics.Check() != nil {
		return c, fmt.Errorf("METRICAS_METRICS_LISTEN must be host:port or :port, got %q", c.metrics.Listen)
	}
	if _, ok := translations[c.lang]; !ok {
		return c, fmt.Errorf("METRICAS_LANG must be pt or en, got %q", c.lang)
	}
	return c, nil
}

// healthURL is where the container healthcheck finds the server. It follows
// METRICAS_LISTEN: a wildcard or empty host means "this machine".
func healthURL(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", err
	}
	switch host {
	case "", "0.0.0.0", "::":
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, port) + "/healthz", nil
}

func healthcheck() int {
	u, err := healthURL(env("METRICAS_LISTEN", ":8080"))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(u) // #nosec G107 -- local health probe, URL built from our own listen address
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func main() {
	health := flag.Bool("healthcheck", false, "probe the local server and exit (for the container healthcheck)")
	imp := flag.Bool("import", false, "read a daily summary (an export, plain or gzip) from stdin into the database and exit; days already there stay")
	replace := flag.Bool("replace", false, "with -import: replace the values already there")
	flag.Parse()
	if *health {
		os.Exit(healthcheck())
	}
	if !*imp { // -import is a command a person runs: plain text
		logkit.Init("metricas", version) // one JSON object per line from here on
	}
	cfg, err := loadConfig()
	if err != nil {
		logkit.Fatal(err)
	}
	tmpl, err := template.ParseFS(templateFS, "templates/*.html")
	if err != nil {
		logkit.Fatal(err)
	}
	queries, err := loadQueries(cfg.queries)
	if err != nil {
		logkit.Fatal(err)
	}
	st, err := openStore(cfg.db)
	if err != nil {
		logkit.Fatal(err)
	}
	defer st.Close()
	st.maxGap = cfg.maxGap
	if *imp {
		n, err := st.load(os.Stdin, cfg.loc, *replace)
		if err != nil {
			logkit.Fatal(fmt.Errorf("import: %w", err)) // #nosec G706 -- our own stdin, quoted values
		}
		log.Printf("import: %d values", n)
		return
	}
	app := newServer(cfg, tmpl)
	if cfg.numerosURL != "" {
		app.space = newSpaceReader(cfg.numerosURL)
	}
	var exp *exporter
	if cfg.exportDir != "" {
		exp = &exporter{st: st, dir: cfg.exportDir, loc: cfg.loc, now: time.Now}
	}
	app.refresh(st)
	m := app.newMetrics()
	m.Health(app.dbHealth(st)) // the pages come from memory: a database that is down doesn't stop them
	srv := &http.Server{
		Addr:              cfg.listen,
		Handler:           m.HTTP(app.routes()),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second, // keep every handler's own budget below this
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	loki := newPromAPI(cfg.loki, "/loki/api/v1/query")
	col := &collector{
		st:      st,
		queries: queries,
		sources: map[string]querier{
			"prometheus": newPromAPI(cfg.prometheus, "/api/v1/query"),
			"loki":       loki,
		},
		maxGap:   cfg.maxGap,
		backfill: cfg.backfill,
		now:      time.Now,
		updated:  func() { app.refresh(st); exp.kick() },
	}
	if _, ok := queries["top_paths"]; ok {
		col.routes = loki
	}
	go col.run(ctx)
	if app.space != nil {
		go app.space.run(ctx, nil) // read on every visit from memory; nothing to rebuild
	}
	if err := m.Start(ctx, cfg.metrics.Listen); err != nil {
		logkit.Fatal(err)
	}
	log.Printf("metricas %s listening on %s", version, cfg.listen)
	if err := app.probes.Serve(ctx, srv); err != nil { // returns after the requests in flight end
		logkit.Fatal(err)
	}
}
