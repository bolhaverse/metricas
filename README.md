# metricas

One public page that shows how big a Mastodon instance is, in numbers anyone can read: data sent,
speed, requests and the work done behind the scenes, today, this week, month and year, with charts,
records and how many people are connected right now. It runs at
[metricas.bolha.us](https://metricas.bolha.us).

Every 10 minutes it reads the bucket that just closed from Prometheus and Loki and keeps the numbers
in SQLite. The page is built from there: a visit never runs a query, and nothing on the page is about
a person.

## Contents

- [What it shows](#what-it-shows)
- [How it works](#how-it-works)
- [Install](#install)
- [Queries](#queries)
- [Testing and security](#testing-and-security)
- [Architecture](#architecture)
- [Development](#development)
- [License](#license)

## What it shows

- **Data sent**, split into photos and videos (the media cache), site and apps, and other servers.
- **Speed**: the average over the period and the busiest 10 minutes.
- **Requests**, split into media, site and apps, other fediverse servers and the live timeline.
- **Behind the scenes**: background jobs done by Sidekiq, and five of them in plain words (deliveries
  to the fediverse, posts received, push notifications, link previews, e-mails).
- **Connected now**: clients with the live timeline open.
- **Four periods**: today by hour, the last 7 and 30 days by day, the last 12 months by month. The year
  adds a calendar of the data sent and a month by month table; data sent is compared with the same
  stretch of the period before.
- **Busiest addresses**: the ten route shapes with the most requests in the period
  (`/api/v1/statuses/:id`, never a real address: see
  [decision 0003](docs/decisions/0003-top-routes.md)).
- **Space used** (database, Redis, media, search), read from numeros when `METRICAS_NUMEROS_URL` is set.
- **Records** since the count began, and a "how we count" legend.

Pages are in Portuguese and English. Release notes are at `/release-notes` (and
`/release-notes.json`). `/status` answers `ok` while the numbers are fresh and 503 `stale` when no
bucket was stored for 45 minutes (for monitoring); `/healthz` only says the server is up.

## How it works

1. Shortly after each 10-minute boundary (2 minutes later, so the last log lines and scrapes are in),
   the collector runs one instant query per metric for the bucket that closed.
2. Each source's numbers for a bucket are stored together, or not at all. A source that fails is
   retried on the next round, and holes up to `METRICAS_MAX_GAP` (48 h) are filled after a restart.
3. After each round the samples are added up into a daily summary, and the page's numbers are rebuilt
   from SQLite: the four periods, their charts and the records. Visitors get that ready-made page.

## Install

You need Prometheus and Loki with the data the [queries](#queries) read.

**Docker:**

```sh
cp .env.example .env   # set METRICAS_PROMETHEUS_URL and METRICAS_LOKI_URL
docker compose up -d
```

**Kubernetes:** one replica (the collector runs in the pod), `Recreate` strategy, a small volume on
a **local** storage class for `/data` (see [docs/decisions/0002](docs/decisions/0002-sqlite-on-local-disk.md):
SQLite does not belong on NFS), the image's user 65532, read-only root filesystem. Allow egress only
to the two query APIs.

| Variable | Default | Meaning |
|---|---|---|
| `METRICAS_PROMETHEUS_URL` | required | base URL of the Prometheus query API |
| `METRICAS_LOKI_URL` | required | base URL of the Loki query API |
| `METRICAS_NAME` | `bolha.us` | how the page names the instance |
| `METRICAS_TIMEZONE` | `UTC` | zone for days and hours on the page |
| `METRICAS_DB` | `/data/metricas.db` | the SQLite file, on a local disk |
| `METRICAS_QUERIES` | built-in | JSON file replacing the queries |
| `METRICAS_SIBLING_URL`, `METRICAS_SIBLING_NAME` | none | a sister page linked in the header and footer |
| `METRICAS_SHIELD_URL` | none | the page of what the WAF blocked (e.g. [escudo](https://gitlab.gutocarvalho.net/open/bolha/escudo)), linked at the end of the page; empty: no such section |
| `METRICAS_NUMEROS_URL` | none | numeros' `numeros.json`, for the space-used card (hidden without it) |
| `METRICAS_MAX_GAP` | `48h` | how far back a missing bucket is still collected |
| `METRICAS_BACKFILL` | `0s` | on an empty database, start this far back |
| `METRICAS_EXPORT_DIR` | none | absolute path of a directory on another machine's disk (NFS is fine) for a daily copy of the summary |
| `METRICAS_LISTEN` | `:8080` | address to listen on; the healthcheck follows it |
| `METRICAS_METRICS_LISTEN` | off | where `/metrics` (Prometheus) listens, like `:9090`; a port of its own, with no sign-in: never publish it |
| `METRICAS_LANG` | `en` | language when the browser asks for neither pt nor en |
| `METRICAS_FAMILY` | `bolha` | look: `bolha` (yellow) or `gcn` (red) |

The image is `registry.gutocarvalho.net/images/metricas:<X.Y.Z-BUILD>`.

**Backup and restore.** The SQLite file is the only copy of the history, so set `METRICAS_EXPORT_DIR`:
each day the summary is written there as `metricas-daily-YYYY-MM-DD.json.gz` (30 days, and the first of
each month for good). To restore into a new database, feed it one of those files; days already there
stay, unless `-replace` ([decision 0004](docs/decisions/0004-daily-summary.md)):

```sh
kubectl exec -i deploy/metricas -- /metricas -import < metricas-daily-2026-12-01.json.gz
```

The same command takes numbers from elsewhere, such as Sidekiq's own count of tasks per day, as
`{"version":1,"timezone":"America/Sao_Paulo","meta":{"jobs_imported_until":"2026-11-16"},"days":{"2026-09-07":{"jobs_total":500}}}`.

## Queries

[queries.json](queries.json) holds one query per metric; replace the whole file with
`METRICAS_QUERIES` to fit your setup. Each runs as an instant query at the end of a bucket and must
return one number. The built-in ones are bolha.us's:

- **Edge logs in Loki** (nginx JSON access logs shipped by Grafana Alloy, labels `job`, `kind`,
  `vhost`): bytes and requests for the media cache and for the instance. "Other servers" are inbox,
  `.well-known` and nodeinfo paths, or a user agent that names its own site (`+https://…`) and is not
  a bot or crawler; bots count as site and apps.
- **The Mastodon Prometheus exporter** (`MASTODON_PROMETHEUS_EXPORTER_*`, Mastodon 4.4+, with
  detailed Sidekiq metrics): `sidekiq_stats_processed` for the total and `sidekiq_jobs_total` by
  `job_name` for the five named kinds (e-mails: the `mailers` queue minus failed attempts).
- **The streaming server's own metrics** (`/metrics` on its port): `connected_clients`.
- **`top_paths`** (optional) is a ranking, not a number: one series per route shape, label `p`. It
  is collected on its own, and only shapes matching the known Mastodon routes in `routes.go` are
  kept. Leave it out to hide the ranking.

## Testing and security

**Every pipeline.** GitLab CI ([`.gitlab-ci.yml`](.gitlab-ci.yml), plus the shared security
stage from `open/base/ci-templates`, file `security.yml`) runs on every push to `main` and on
merge requests. The image is built and published only from `main`.

- Blocking (the pipeline fails and no image is published):
  - `go vet`, a `gofmt` check and the test suite;
  - `govulncheck`: known vulnerabilities in Go code paths this app actually reaches;
  - `betterleaks`: secrets committed to the repository;
  - `trivy`: critical vulnerabilities that have a fix, secrets and misconfigurations.
- Informative (reported, not blocking): `gosec`, `semgrep`, `hadolint` (Dockerfile), `yamllint`,
  and `poutine` (security of the CI pipeline itself).

**The test suite** runs the real routes, templates and SQLite:

- security headers on every response, and no inline script or style in any page, with and without
  data, so the CSP really holds;
- the query file: every metric present, nothing unknown, sources checked;
- the query client against a fake API (parameters, errors, one-series answers only);
- the collector with fake sources and a fake clock: only closed buckets, a failing source neither
  stored nor retried in the same round, holes filled later, counter resets counted as zero;
- the sums: today and the week in the page's time zone, average and peak speed, cache share, records;
- numbers and dates in both languages, the page with data in pt and en, the empty and the late page;
- language choice, every text in both languages, panics contained, healthcheck and settings.

**Reviews.** 2026-11-16: a guided code review (OWASP Top 10 / ASVS) before launch. It found nothing a
visitor can exploit; the hardening it suggested is in 0.1.2 (no redirects followed from the query APIs,
bounded values and percentages, escaped upstream errors in the log, no directory listing, `Vary` and
private caching). No penetration test yet.

**Reporting a vulnerability.** Write to contato@gutocarvalho.net. Please don't open a public
issue for it.

## Architecture

**Why it exists.** People ask how big the bubble is. A public Grafana dashboard would expose a
monitoring tool to the internet and query Prometheus on every visit; this app asks once every 10
minutes and shows a plain page made for people who are not technical. The numbers about people and
posts live in its sister app, [numeros](https://gitlab.gutocarvalho.net/open/bolha/numeros), which
reads the Mastodon database instead.

**Components.**

```
                       every 10 min                       ┌─ Prometheus (Mastodon exporter, streaming)
metricas ── collector ─────────────── instant queries ────┤
   │            │                                         └─ Loki (edge logs)
   │            └─▶ SQLite on a local disk (one row per metric per 10 min)
   └─ page ◀── numbers rebuilt after each round ◀── SQLite
browser ──HTTPS──▶ reverse proxy ──HTTP──▶ metricas (page only; no query per visit)
```

**Where data lives.** In the SQLite file: sums per 10 minutes (bytes, request counts, job counts,
connections), which source answered for each bucket, and the daily summary. A copy of the summary goes
to `METRICAS_EXPORT_DIR`, when set. No IP, account, URL or user agent is stored;
those stay in the sources. The browser gets one cookie, the language.

## Development

See [AGENTS.md](AGENTS.md) for the commands, the map of the code and the rules a change must keep,
and [docs/decisions/](docs/decisions/) for why the expensive choices were made.

## License

MIT. See [LICENSE](LICENSE).
