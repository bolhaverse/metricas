# 0003. A ranking of route shapes, and space read from numeros

- Status: Accepted
- Date: 2026-11-17

## Context

Rule 0 says the page stores and shows sums only, never an IP, account, URL or user agent. People
asked for the ten busiest addresses of the instance. Raw addresses carry account names, post ids
and query strings (some with `access_token=` or OAuth `code=`), and anyone can send requests to a
made-up address to get words onto a public page. They also asked for the space used (database,
Redis, media, search), which numeros already measures with credentials metricas does not have.

## Decision

- Keep a ranking of **route shapes**, not addresses. The Loki query (`top_paths`, optional) drops
  the query string and replaces account names, tags and numbers with `:user`, `:tag` and `:id`,
  counting only 2xx/3xx answers. In Go the shape is cleaned again and kept only if it matches a
  fixed list of Mastodon route patterns (`routes.go`); everything else is dropped.
- Store the top 40 shapes per 10-minute bucket in `route_hit`, for 8 days only. Collect it as its
  own step (`collected.source = "routes"`), so a failing ranking never holds back the numbers.
- Read the space used from numeros' public `numeros.json` inside the cluster
  (`METRICAS_NUMEROS_URL`), keep the last answer in memory, and show it in numeros' binary units so
  both pages agree. No answer hides the card.

## Consequences

The ranking is approximate in the tail (top 40 per bucket, summed). A route Mastodon adds later
shows up only after its pattern is added. metricas now depends on numeros for one card, and the
pod may reach numeros' port (network policy, GET `/numeros.json` only).
