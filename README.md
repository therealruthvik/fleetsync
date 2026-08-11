# FleetSync

A Kubernetes operator that propagates a ConfigMap to a fleet of clusters, detects when a
target drifts from the source, and either corrects it or just reports it — your choice, per
`FleetSync` object.

```yaml
apiVersion: fleetsync.fleetsync.dev/v1alpha1
kind: FleetSync
metadata:
  name: fleetsync-demo
spec:
  clusterSelector:
    matchLabels: {env: prod}
  source:
    configMapRef: {name: app-config, namespace: platform}
  driftPolicy: correct        # or: report
  syncInterval: 60s
status:
  conditions:
    - {type: Ready, status: "True"}
  clusters:
    - name: prod-us-east
      phase: Synced
      lastSync: "2026-08-11T05:14:03Z"
    - name: prod-eu-west
      phase: Synced
      lastSync: "2026-08-11T05:25:17Z"
```

## Why

Most "propagate config to N clusters" setups are a CI job with a for-loop over kubeconfigs.
That works until one cluster is unreachable, or someone edits the target directly and nobody
notices. FleetSync is a real controller: it owns the reconcile loop, tolerates individual
cluster failures without blocking the rest of the fleet, and treats drift as a first-class
thing to detect and act on — not just an initial `kubectl apply`.

## How it works

```mermaid
flowchart LR
    subgraph mgmt["Management cluster"]
        FS["FleetSync object\n(spec: selector, source, policy)"]
        CM["Source ConfigMap"]
        SEC1["Secret: kubeconfig\n(label env=prod)"]
        SEC2["Secret: kubeconfig\n(label env=prod)"]
        R["FleetSync controller"]
    end

    subgraph c1["Target cluster A"]
        TCM1["ConfigMap"]
    end
    subgraph c2["Target cluster B"]
        TCM2["ConfigMap"]
    end

    FS -->|reconcile| R
    R -->|read| CM
    R -->|resolve via clusterSelector| SEC1
    R -->|resolve via clusterSelector| SEC2
    SEC1 -.build client.-> R
    SEC2 -.build client.-> R
    R -->|hash + compare, create/correct| TCM1
    R -->|hash + compare, create/correct| TCM2
    R -->|write per-cluster status| FS
```

Each reconcile:

1. Fetches the `FleetSync` object and the source `ConfigMap`.
2. Lists the kubeconfig `Secret`s in the same namespace matching `spec.clusterSelector` — one
   Secret per fleet member, the same convention Argo CD and cluster-api use.
3. For each matched cluster, builds a `client.Client` from its kubeconfig and fans out
   concurrently-in-effect (sequentially per reconcile, but isolated per cluster — see below).
4. Hashes the source `ConfigMap.Data` and compares it against what's actually on the target.
   - Missing → create it.
   - Matches → nothing to do.
   - Differs (drift) → `driftPolicy: correct` re-applies the source; `driftPolicy: report`
     records the drifted keys in status and leaves the cluster alone.
5. Rolls every cluster's result up into `Ready` / `Progressing` / `Degraded` conditions on the
   `FleetSync` object, and requeues after `spec.syncInterval`.

**Partial failure is a first-class case, not an afterthought.** One unreachable cluster
produces a `Failed` entry in `status.clusters` with a message — it does not fail the reconcile
or block the other clusters from syncing. This is the detail that separates an operator from
a for-loop.

**Status writes are conditional, not unconditional.** Writing `status` on every reconcile pass
— even when nothing changed — bumps the object's `resourceVersion`, which re-triggers the
watch and queues another reconcile, which does it again. Left unchecked this turns into a
self-sustaining loop that reconciles far faster than `syncInterval` and burns apiserver
traffic for no reason. FleetSync only writes status when it actually changed.

## Quickstart

```sh
make demo
```

Spins up three [kind](https://kind.sigs.k8s.io/) clusters (one management, two targets),
installs the CRD, seeds a source `ConfigMap` and per-cluster kubeconfig `Secret`s, applies a
`FleetSync` object, runs the operator locally against the management cluster, then hand-edits
the `ConfigMap` on one target to inject drift and shows the operator correct it back — all
against real, ephemeral clusters, no mocks. Tear down with `make demo-clean`.

A recorded run is in [`docs/demo.cast`](docs/demo.cast) — play it with:

```sh
asciinema play docs/demo.cast
```

## Status conditions

| Condition     | Meaning                                                              |
|---------------|------------------------------------------------------------------------|
| `Ready`       | Every matched cluster is `Synced` or `DriftCorrected`.                 |
| `Progressing` | At least one cluster hasn't reached a terminal phase yet.              |
| `Degraded`    | At least one cluster is `Failed` (unreachable, RBAC error, etc).       |

Per-cluster `status.clusters[].phase` is one of `Pending`, `Syncing`, `Synced`,
`DriftDetected`, `DriftCorrected`, `Failed`. Note that `DriftCorrected` is a transient value —
the write that records it changes the object and immediately triggers one more reconcile,
which (finding no more drift) settles to `Synced`. It's real, it's just fast; don't build
automation that polls for it specifically.

## Metrics

Exposed via the controller-runtime metrics endpoint (`:8080/metrics` by default):

- `fleetsync_clusters_synced{fleetsync,cluster}` — gauge, 1 if that cluster's applied config
  currently matches source, 0 otherwise.
- `fleetsync_drift_detected_total{fleetsync,cluster}` — counter, incremented every reconcile
  that found drift on that cluster (regardless of policy).

## Testing

```sh
make test
```

Runs against two real [envtest](https://book.kubebuilder.io/reference/envtest.html) API
servers — one standing in for the management cluster, one for a fleet member — not mocks. The
only thing faked is which cluster a Secret name resolves to (`ClusterClientFactory` is an
interface for exactly this reason). Covers: initial sync, drift correction, drift reporting
without mutation, one unreachable cluster not blocking a healthy one, finalizer-driven cleanup
on delete, and a missing source ConfigMap.

## Scope

**In scope:** CRD + status subresource, finalizer + owner refs, multi-cluster fan-out with
per-cluster status, drift detection via content hashing, correct/report policy,
`Ready`/`Progressing`/`Degraded` conditions, Prometheus metrics, envtest coverage.

**Deliberately out of scope:** admission webhooks, a UI, a Helm chart for the operator
itself, RBAC beyond kubebuilder's generated defaults.

## Development

```sh
make manifests generate    # regenerate CRD/RBAC/deepcopy after editing api/v1alpha1
make test                  # envtest suite
make run                   # run the operator against your current kubeconfig context
```

Requires Go 1.24+, Docker (for `kind`), and `kubectl`.

## License

Apache 2.0 — see [LICENSE](LICENSE) if present, or the header in each source file.
