# 0002. SQLite on a local disk, never on NFS

- Status: Accepted
- Date: 2026-11-16

## Context

The app keeps one row per metric for every 10-minute bucket. That file is the only long-term copy of
the numbers: Prometheus keeps about 10 days and Loki 14, while the page shows records "since the
count began". Losing the file loses the history for good.

The other apps in the bolha-us namespace keep their files on the `nfs-csi` storage class. SQLite in WAL
mode needs shared memory and file locking that network filesystems do not provide reliably; the SQLite
documentation says WAL does not work over a network filesystem.

## Decision

- The database lives on a node-local volume (`local-path` storage class in Kubernetes, a named volume in
  Docker), in WAL mode, with a single writer connection.
- `METRICAS_DB` points at it; the README and the Kubernetes example say "local disk".
- The volume is backed up by the cluster's daily Velero file-system backup.

## Consequences

- The pod is tied to the node that holds the volume; if that node is gone, the pod waits until the
  volume is restored. Acceptable for a public statistics page.
- If the history ever needs to survive a lost node without a restore, export a daily JSON summary to
  object storage instead of moving the SQLite file to NFS.
