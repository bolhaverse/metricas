# 0004. A daily summary, exported off the node

- Status: Accepted
- Date: 2026-12-01

## Context

The page gained a month and a year. Reading them from the 10-minute samples means adding up a million
rows a year every 10 minutes, and the only copy of the numbers is a file on one node's disk
(decision 0002), with the cluster backup as the only other one, kept for 30 days. Prometheus keeps 10
days and Loki 14, so nothing can be collected again.

## Decision

- `daily` holds one value per local day and metric (sums, coverage, the busiest bucket, the most
  connections, the space used) and `daily_route` the top 40 route shapes per day. Both are kept
  forever; ten years are about 3 MB. The 10-minute samples are still kept too (about 40 MB a year).
- It is rebuilt after each round for the days a late bucket can still change (`METRICAS_MAX_GAP` plus
  one), and for every day on the first run. A rebuild never replaces a day by numbers that cover
  less time, so restored days survive a new, half-empty database.
- With `METRICAS_EXPORT_DIR`, one gzip JSON file per day goes to that directory: 30 days, and the
  first of each month for good. These are plain files written whole and renamed, so unlike the
  database they may live on NFS. Writing runs beside the collector: a stuck disk holds back nothing.
- `metricas -import` reads such a file from stdin, all or nothing, and refuses anything it would not
  write itself. Days already there stay, unless `-replace`.
- Comparisons read the samples, for the same stretch of the period before, and show only when the
  edge logs covered 95% of both.

## Consequences

Days are fixed in the zone they were added up in: changing `METRICAS_TIMEZONE` later leaves the old
days as they were. After a restore the hours of today and the comparisons start over, since they
need samples. The first run loads all samples at once: memory grows with the history (about 150 MB for
400 days), so an old database may need a higher limit for that one start.
