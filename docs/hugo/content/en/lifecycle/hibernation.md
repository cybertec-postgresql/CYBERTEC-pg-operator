---
title: "Cluster hibernation"
date: 2026-12-21T14:26:51+01:00
draft: false
weight: 2130
---

A PostgreSQL cluster can be hibernated to release compute resources while keeping its data volumes. Hibernation is controlled declaratively with `spec.lifecycle.phase`:

```yaml
apiVersion: cpo.opensource.cybertec.at/v1
kind: postgresql
metadata:
  name: cluster-1
spec:
  numberOfInstances: 3
  lifecycle:
    phase: "stopped"
```

## What the operator does

While `spec.lifecycle.phase` is `"stopped"`, the operator derives the effective state from the manifest:

- The PostgreSQL StatefulSet is scaled to `0` replicas, even when `min_instances` is configured.
- Connection pooler Deployments are scaled to `0` replicas.
- Logical backup and pgBackRest backup CronJobs are suspended.
- Database-dependent reconciliation is skipped while no pods are running.
- The PodDisruptionBudget allows zero unavailable pods (`minAvailable: 0`).
- Persistent volumes are retained even if `when_scaled: delete` is configured for the operator.

Configuration changes, such as updating parameters or backup settings, are still
applied while the cluster is stopping or stopped without bringing it back up.

## Status values

The operator reports the progress using `status.PostgresClusterStatus`:

- `Stopping` means hibernation was requested and the StatefulSet or its pods are still shutting down.
- `Stopped` means the StatefulSet is scaled to `0` and no PostgreSQL pods remain.

## Waking up

Remove `spec.lifecycle.phase` or set it to an empty string:

```yaml
spec:
  lifecycle:
    phase: ""
```

The operator scales the StatefulSet and poolers back to their configured replica
counts, resumes backup CronJobs, and reconciles database objects again. The
status moves through `Updating` while pods become ready and then to `Running`.
