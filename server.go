package main

import (
	"bytes"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"gitlab.gutocarvalho.net/open/bolha/metricas/internal/relnotes"

	"gitlab.gutocarvalho.net/open/base/goweb/probe"
)

type server struct {
	cfg   config
	tmpl  *template.Template
	texts map[string]map[string]string // translations with {name} and {sibling} filled in
	view  atomic.Pointer[view]         // the numbers, rebuilt after each collection round
	space *spaceReader                 // space used, from numeros (nil when not configured)
	now   func() time.Time

	probes *probe.Probes // /livez, /readyz and the stop
}

func newServer(cfg config, tmpl *template.Template) *server {
	s := &server{probes: probe.New(), cfg: cfg, tmpl: tmpl, texts: map[string]map[string]string{}, now: time.Now}
	if s.cfg.loc == nil {
		s.cfg.loc = time.UTC
	}
	r := strings.NewReplacer("{name}", cfg.name, "{sibling}", cfg.siblingName)
	for lang, t := range translations {
		m := map[string]string{}
		for k, v := range t {
			m[k] = r.Replace(v)
		}
		s.texts[lang] = m
	}
	s.view.Store(&view{})
	return s
}

// refresh rebuilds the numbers from the store. On error the page keeps the previous numbers.
func (s *server) refresh(st *store) {
	if items := s.space.fresh(s.now()); len(items) > 0 {
		if err := st.saveSpace(s.now().In(s.cfg.loc), items); err != nil {
			log.Printf("space: %v", err)
		}
	}
	v, err := buildView(st, s.cfg.loc)
	if err != nil {
		log.Printf("view: %v", err)
		return
	}
	s.view.Store(v)
}

func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	s.probes.Register(mux)                      // /livez and /readyz
	mux.Handle("GET /healthz", s.probes.Live()) // the old name, for the container healthcheck
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		fmt.Fprint(w, "User-agent: *\nDisallow: /\n")
	})
	assets, err := fs.Sub(assetFS, "assets")
	if err != nil {
		panic(err)
	}
	files := http.StripPrefix("/assets/", http.FileServerFS(assets))
	mux.HandleFunc("GET /assets/", func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/") { // no directory listings
			s.renderError(w, r, http.StatusNotFound)
			return
		}
		files.ServeHTTP(w, r)
	})
	// /status is for monitoring: "ok" while the numbers are fresh, 503 "stale" when the collector
	// has not stored a bucket for 45 minutes. /healthz stays "ok" while the server runs (liveness).
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		v := s.view.Load()
		if v == nil || !v.Ready || s.now().Sub(v.Through) > 45*time.Minute {
			w.WriteHeader(http.StatusServiceUnavailable)
			fmt.Fprintln(w, "stale")
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /release-notes", s.handleNotes)
	mux.Handle("GET /release-notes.json", relnotes.JSONHandler("metricas", version, releases))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.renderError(w, r, http.StatusNotFound)
	})
	return recoverPanics(securityHeaders(mux))
}

// securityHeaders go on every response. The CSP allows only the app's own files: no
// inline script or style, no third party. Loosen it per directive, with a comment
// saying why, when a page really needs more.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		// connect-src 'self': the edge injects the bolha.io menu (bolha-bar) from /__bolha/ on this
		// same origin, and it loads its list of services with fetch.
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'self'; img-src 'self'; script-src 'self'; connect-src 'self'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		h.Set("X-Robots-Tag", "noindex, nofollow")
		next.ServeHTTP(w, r)
	})
}

// recoverPanics turns a panic in one request into a 500 for that request only, and
// logs the stack. The visitor never sees the panic text.
func recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				slog.Error("panic", "method", r.Method, "path", r.URL.Path, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
				http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// page is what every template gets.
type page struct {
	Name       string
	SiblingURL string
	ShieldURL  string // escudo: what the WAF blocked; empty hides the section
	ShieldName string
	M          metricsPage
	Lang       string
	Family     string // bolha | gcn: picks the accent and the "part of" link (VISUAL.md)
	T          map[string]string
	Version    string
	Path       string
	Notes      bool
	Releases   template.HTML
	Status     int
}

func (s *server) newPage(w http.ResponseWriter, r *http.Request) page {
	lang := s.language(w, r)
	return page{Name: s.cfg.name, SiblingURL: s.cfg.siblingURL, ShieldURL: s.cfg.shieldURL, ShieldName: s.cfg.shieldName, Lang: lang, Family: s.cfg.family, T: s.texts[lang], Version: version, Path: r.URL.Path}
}

func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	p.M = buildPage(s.view.Load(), s.space.items(), p.Lang, s.cfg.loc, s.now())
	s.render(w, http.StatusOK, "index.html", p)
}

func (s *server) handleNotes(w http.ResponseWriter, r *http.Request) {
	p := s.newPage(w, r)
	p.Notes, p.Releases = true, relnotes.HTML(releases)
	s.render(w, http.StatusOK, "notes.html", p)
}

// renderError shows a translated error page. Never put an internal error's text
// (database, upstream API, file paths) on a page: log it and show the status.
func (s *server) renderError(w http.ResponseWriter, r *http.Request, status int) {
	p := s.newPage(w, r)
	p.Status = status
	s.render(w, status, "error.html", p)
}

// render executes into a buffer first, so a template error becomes a clean 500
// instead of half a page.
func (s *server) render(w http.ResponseWriter, status int, name string, data page) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, name, data); err != nil {
		log.Printf("template %s: %v", name, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// the numbers change every 10 minutes, and the page depends on the language (cookie, header):
	// no shared cache may keep it
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Set("Vary", "Accept-Language, Cookie")
	w.WriteHeader(status)
	w.Write(buf.Bytes()) // #nosec G104 -- the client went away; nothing to do
}
