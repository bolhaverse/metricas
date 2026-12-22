# Changelog

All notable changes to metricas. Versions follow [SemVer](https://semver.org/); images are
published as `registry.gutocarvalho.net/images/metricas:<version>-<build>`.

## 0.5.0 — 2026-12-22

- `/livez` and `/readyz`, for Kubernetes: the first says the process answers, the second that it can take requests (it is not stopping). `/healthz` stays as it was.
- A stop or an update no longer cuts the requests in progress.
- `/metrics` for Prometheus, on a port of its own: `METRICAS_METRICS_LISTEN` (e.g. `:9090`), off by default.
- The log is one JSON object per line, plain text on a terminal.

## 0.4.0 — 2026-12-05

- Novo: o fim da página leva ao escudo.bolha.io, que mostra o que o firewall da bolha barrou. / New: the end
  of the page links to escudo.bolha.io, which shows what the bubble's firewall blocked.
- Para quem hospeda: `METRICAS_SHIELD_URL`; sem ela, a seção não aparece. / For those who host it:
  `METRICAS_SHIELD_URL`; without it the section is not shown.

## 0.3.0 — 2026-12-01

- Novo: os números do mês e do ano, além de hoje e da semana, com um gráfico para cada período (por hora,
  por dia ou por mês), um calendário dos dados enviados e uma tabela mês a mês. Os dados enviados são
  comparados com o período anterior quando os dois foram contados por inteiro. O espaço usado passa a ter
  histórico, e os endereços mais acessados também valem para o mês e o ano. / New: the numbers of the
  month and the year, besides today and the week, with a chart for each period (per hour, day or month),
  a calendar of the data sent and a month by month table. Data sent is compared with the period before
  when both were counted in full. Space used now has a history, and the busiest addresses cover the
  month and the year too.
- Para quem hospeda: resumo diário guardado para sempre, cópia diária fora do servidor
  (`METRICAS_EXPORT_DIR`) e `metricas -import` para restaurar. / For those who host it: a daily summary
  kept forever, a daily copy off the server (`METRICAS_EXPORT_DIR`) and `metricas -import` to restore it.

## 0.2.0 — 2026-11-17

- Novo: os endereços mais acessados, hoje e nos últimos 7 dias, como `/api/v1/statuses/:id` (nomes de
  conta e números trocados, só endereços conhecidos do Mastodon). Novo: o espaço usado pelo banco,
  Redis, fotos e vídeos e busca, o mesmo que o numeros mostra. / New: the busiest addresses, today and
  in the last 7 days, as `/api/v1/statuses/:id` (account names and numbers replaced, known Mastodon
  addresses only). New: the space used by the database, Redis, photos and videos and search, the same
  numeros shows.

## 0.1.3 — 2026-11-17

- "E-mails enviados" passa a contar de verdade: o Mastodon manda e-mail por uma tarefa genérica, e a
  contagem agora olha a fila de e-mails, sem as tentativas que falharam. Os números dos quadros ficam
  na mesma linha mesmo quando um título quebra em duas, e o gráfico de tarefas diz que é o sidekiq. /
  "E-mails sent" now really counts: Mastodon sends e-mail through a generic job, so the count now reads
  the mailers queue, minus failed attempts. Tile numbers line up even when a title wraps, and the tasks
  chart says it is sidekiq.

## 0.1.2 — 2026-11-16

- Endereço `/status` para o monitoramento: responde "stale" quando a contagem parou. Ajustes de
  segurança vindos de uma revisão do código. / A `/status` endpoint for monitoring: it answers "stale"
  when the count has stopped. Security hardening from a code review.

## 0.1.1 — 2026-11-16

- O menu da bolha (botão "● bolha" no canto da página) passa a funcionar aqui. / The bolha menu (the
  "● bolha" button in the corner) now works here.

## 0.1.0 — 2026-11-16

- Primeira versão / first version. Uma página pública com o tamanho do bolha.us: dados enviados,
  velocidade, acessos e tarefas nos bastidores, hoje e nos últimos 7 dias, com gráficos, recordes
  e quem está conectado agora. Os números são somados a cada 10 minutos; a página nunca consulta
  nada na hora da visita. / One public page with how big bolha.us is: data sent, speed, requests
  and background tasks, today and over the last 7 days, with charts, records and who is connected
  right now. Numbers are added up every 10 minutes; a visit never triggers a query.
