# AGENTS.md — metricas


## Commands

```sh
gofmt -l .                  # must print nothing
go vet ./...
go test -p 1 ./...          # what CI runs (no -race: CI builds with CGO_ENABLED=0)
go install golang.org/x/vuln/cmd/govulncheck@v1.9.0 && "$(go env GOPATH)/bin/govulncheck" ./...
~/storage/bin/sec-check .   # the CI security gates, locally
docker build --build-arg BUILD=local -t metricas:local .
```

Run it: `go run .` and open http://127.0.0.1:8080. Settings are METRICAS_* variables
(`.env.example`).

## Map

| File | What it holds |
|---|---|
| `main.go` | config from env (METRICAS_*), `-healthcheck`, the HTTP server with its timeouts, the collector goroutine, JSON logs and the stop (goweb `logkit`, `probe`) |
| `ops.go`, `ops_test.go` | `/metrics`, `/livez`, `/readyz` (goweb decisions 0018, 0020): `/metrics` only on the METRICAS_METRICS_LISTEN listener, never on the app's port |
| `queries.json` | the built-in query per metric (bolha.us's); `METRICAS_QUERIES` replaces it |
| `sources.go` | metric keys, query file loading and validation, the Prometheus/Loki instant-query client |
| `collector.go` | 10-minute buckets: which are due, collecting one source per bucket, retries and holes |
| `routes.go` | the busiest route shapes: allowed patterns, collected on its own step (decision 0003) |
| `space.go` | space used, read from numeros' `numeros.json` (METRICAS_NUMEROS_URL): in memory for the card, one size per day in the summary |
| `store.go` | SQLite (WAL, local disk only): samples per bucket and metric, which source answered |
| `daily.go` | the daily summary: one value per local day and metric, rolled up after each round (decision 0004) |
| `export.go` | the daily copy of the summary (METRICAS_EXPORT_DIR) and `-import` |
| `view.go` | the four periods, their columns, comparison, calendar, months and records, in METRICAS_TIMEZONE |
| `page.go` | numbers and dates in pt/en, the page's data (tiles, bars, rows, cards) |
| `metricas_test.go` | tests for the files above (fake sources, fake clock, real SQLite) |
| `server.go` | routes, security headers, panic recovery, page rendering, error pages |
| `i18n.go` | every text in pt and en; language from `?lang=`, cookie, Accept-Language, METRICAS_LANG |
| `version.go` | version `X.Y.Z-BUILD` from `VERSION` + CI build number; releases from `CHANGELOG.md` |
| `internal/relnotes/` | copy of open/gcn/relnotes (update with its `sync.sh`, never by hand) |
| `templates/` | `base.html` (head/foot), `index.html` (the page, with the `chart`, `lists` and `row` blocks), `notes.html`, `error.html` |
| `assets/` | `style.css` (copy from open/base/ui, never edited here); `metricas.css` (periods, charts, bars; heights as `hNN` classes); nothing inline |
| `VISUAL.md` | the visual standard (copy from open/base/ui) |
| `daily_test.go` | tests for the daily summary, the periods, export and import |
| `server_test.go` | tests for everything above |
| `.gitlab-ci.yml` | shared security stage + test job + image build on `main` |
| `Dockerfile`, `docker-compose.yml`, `.env.example` | how it runs |
| `docs/decisions/` | one short file per decision that is expensive to change (data model, sign-in, grants, storage) |

## Rules a change must keep

0. **Numbers, not people.** Store and show sums only: never an IP, account, URL or user agent (the
   one exception, route *shapes* such as `/api/v1/statuses/:id`, is decision 0003). A bucket's
   values from one source are stored together or not at all. The SQLite file stays on a local disk
   (docs/decisions/0002). A visit never queries Prometheus or Loki.

1. **Security headers on every response**, errors and assets included: strict CSP with no
   `unsafe-inline`, `nosniff`, `Referrer-Policy`, frame denial (`TestSecurityHeadersEverywhere`).
   Pages have no inline script, style or event handler (`TestPagesHaveNothingInline`). If a page
   needs more, loosen one directive and write why next to it.
2. **No internal detail on a page.** Database, upstream or file errors are logged; the visitor
   gets the translated error page with the status (`renderError`). Panics cost one request a 500
   (`TestPanicIsContained`).
3. **The healthcheck follows METRICAS_LISTEN** in every form (`:8080`, `0.0.0.0:9000`, `[::1]:7000`)
   (`TestHealthURL`). Never hardcode the port anywhere else.
4. **Timeouts and limits.** The server has read/write/idle timeouts and a header limit. Every
   handler's own work (outbound calls included) must finish well inside `WriteTimeout`. Every
   read from the network or a client has a size limit (`http.MaxBytesReader`, `io.LimitReader`).
   Outbound HTTP clients have a timeout.
5. **Both languages.** Every text exists in pt and en (`TestTextsInBothLanguages`); e-mails and
   messages the app sends too.
6. **Tests run in CI for real.** If a test needs PostgreSQL or Redis, add the service to the CI
   test job (template in `.gitlab-ci.yml`) and make the test refuse a database whose name does
   not end in `_test`. A test skipped in CI is a gap.
7. **Config only from env**, validated at start with a message that says what is expected.
   Secrets never in the repository, the image or the logs.
8. **Container**: static binary, distroless nonroot (65532), read-only root, no capabilities.
9. **The look is [VISUAL.md](VISUAL.md)**, from `open/base/ui`: `assets/style.css` and
   `VISUAL.md` are copies made by its `sync.sh` (never edit them here; app rules go in a second
   stylesheet) and its `check.sh` must pass. Light and dark, system fonts, header with the
   bubble, hero, cards, pills, the fixed footer, badges explained on the page. `METRICAS_FAMILY` (`bolha` yellow, `gcn` red) sets the accent;
   `new.sh` picks it from the path (`TestFamily`).
10. **Expensive decisions are written down** in `docs/decisions/` (see its README), in the same
    commit as the change. Read them before undoing something that looks odd.

## Releasing

- `VERSION` holds `X.Y.Z`; CI adds the build number (`X.Y.Z-BUILD`, shown in the footer and in
  `/release-notes.json`). A fix is a patch, a new feature or option a minor, a breaking change a
  major; docs, tests or CI alone need no bump.
- Every version needs its `CHANGELOG.md` entry (`TestChangelogHasVersion`). It is also the public
  `/release-notes` page, so write it for the people who use the app. Unreleased work can sit
  under `## Unreleased`.
- Images go to `registry.gutocarvalho.net/images/<app>` (never the project's own registry). Pin
  the immutable `X.Y.Z-BUILD` tag in deployments.
- Code, comments, commits and the README in English; the app's pages in pt and en. Keep commits
  small with a message that says why.

## Security checks

CI runs `go vet`, the `gofmt` check, the tests and govulncheck in the test job, and the shared
security stage from open/base/ci-templates: betterleaks, govulncheck and trivy block; gosec,
semgrep, hadolint, yamllint, shellcheck and poutine inform. Fix findings at the root; for a
false positive use a narrow `#nosec G### -- reason`, never a broader exception. Before a
release that touches sign-in, permissions, outbound requests or user content, also review it
by hand (`bolha-sec` modes 1+2): scanners don't see authorization.
