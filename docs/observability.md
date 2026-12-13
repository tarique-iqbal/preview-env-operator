# Observability

How to see what the operator and the previews are doing: status, Events, metrics, dashboards and logs. Back to the
[README](../README.md).

- [Status at a glance](#status-at-a-glance)
- [Events](#events)
- [Metrics](#metrics)
- [Scraping](#scraping)
- [Dashboards](#dashboards)
- [Logs](#logs)
- [Useful queries](#useful-queries)

## Status at a glance

```sh
kubectl get pe -A                       # NAMESPACE, NAME, PHASE, URL, EXPIRES, AGE
kubectl get pe -A -o wide               # adds IMAGE
kubectl get pe -A -l previewenv.portfolio.dev/pr-number=1234
kubectl describe pe pr-1234 -n team-a   # conditions and recent Events
```

The `Ready` condition's reason and message say what a preview is waiting for. The full list is in
[API](api.md#conditions-and-reasons).

## Events

The operator records Events (`events.k8s.io/v1`, reporting controller `previewenv-controller`) on the PreviewEnv at
every important transition. Phase Events are emitted only when the phase changes, not on every reconcile.

| Reason | Type | When |
|---|---|---|
| `Provisioned` | Normal | the preview namespace was created |
| `Ready` | Normal | the phase became `Ready` |
| `LimitReached` | Normal | the preview started waiting for a slot under a cap |
| `ScaledToZero` | Normal | the TTL ran out with action `ScaleToZero` |
| `Expired` | Normal | the TTL ran out with action `Delete`; the PreviewEnv is being deleted |
| `RetentionEnded` | Normal | an expired preview reached the end of `--expired-retention` and is being deleted |
| `Deleted` | Normal | cleanup started deleting the preview namespace |
| `CleanupTimeout` | Warning | the namespace was still terminating after `--cleanup-timeout`; the finalizer was released anyway |
| `NamespaceConflict` | Warning | the phase became `Failed`: the namespace exists and isn't ours |
| `HostConflict` | Warning | the phase became `Failed`: an older PreviewEnv holds the host |
| `NoGateway` | Warning | the phase became `Failed`: no Gateway configured |
| `RouteRejected` | Warning | the phase became `Failed`: the Gateway rejected the route |

```sh
kubectl events -n team-a --for previewenv/pr-1234
```

Events of the preview's own objects (pods, the Deployment) are in the preview namespace:
`kubectl events -n preview-team-a-pr-1234`.

## Metrics

The manager serves Prometheus metrics on `:8443/metrics` over HTTPS. Requests need a bearer token whose identity
may `get` the non-resource URL `/metrics`; the deployment includes the ClusterRole
`preview-env-operator-metrics-reader` for that.

### PreviewEnv metrics

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `previewenv_previews` | gauge | `phase` | PreviewEnvs per phase, counted from the cache at scrape time; all five phases are always present, and a PreviewEnv without a phase yet counts as `Pending` |
| `previewenv_time_to_ready_seconds` | histogram | | seconds from creation to the first `Ready`; buckets 5, 10, 30, 60, 120, 300, 600, 1800 |
| `previewenv_expirations_total` | counter | `action`: `Delete`, `ScaleToZero`, `RetentionEnded` | TTL expiries, and deletions at the end of the retention period |
| `previewenv_cleanups_total` | counter | `result`: `Completed`, `TimedOut` | finished cleanups; `TimedOut` means the finalizer was released before the namespace was gone |
| `previewenv_conflicts_total` | counter | `reason`: `NamespaceConflict`, `HostConflict` | PreviewEnvs that entered `Failed` because of a conflict |

**No per-preview labels.** None of the metrics has a name, namespace or host label, so the number of time series
doesn't grow with the number of previews. Per-preview detail is in the status and the Events.

How the values behave:

- Counters move at the same transitions that emit the matching Events.
- `time_to_ready_seconds` is observed once per preview, the first time this manager process sees it become `Ready`.
- Counters and the histogram live in the manager process: they start from zero after a restart (Prometheus' `rate`
  and `increase` handle that), and with leader election only the leader moves them.
- `previewenv_previews` is computed by every replica from its own cache. With more than one replica, aggregate it
  with `max by (phase)`, not `sum`.
- If the gauge can't list PreviewEnvs within 5 seconds, the scrape reports an error for it instead of stale numbers.

### Built-in metrics

controller-runtime adds the usual operator metrics, which cover reconcile performance and errors, so the operator
doesn't duplicate them:

| Metric | Use |
|---|---|
| `controller_runtime_reconcile_total{controller="previewenv", result}` | reconciles by result (`success`, `error`, `requeue`, `requeue_after`) |
| `controller_runtime_reconcile_errors_total{controller="previewenv"}` | failed reconciles |
| `controller_runtime_reconcile_time_seconds{controller="previewenv"}` | reconcile duration |
| `workqueue_depth{name="previewenv"}` | backlog |
| `controller_runtime_webhook_requests_total`, `controller_runtime_webhook_latency_seconds` | admission webhook traffic |
| `rest_client_requests_total` | API server requests by code |

Plus the standard Go and process metrics.

## Scraping

`config/prometheus/monitor.yaml` defines a ServiceMonitor for the Prometheus Operator. It's off by default, because
it needs the Prometheus Operator CRDs. To enable it, uncomment `- ../prometheus` in
`config/default/kustomization.yaml` and redeploy. The ServiceMonitor scrapes over HTTPS with the Prometheus service
account's token; that account must be bound to the metrics reader ClusterRole.

Without the Prometheus Operator, scrape the Service `preview-env-operator-controller-manager-metrics-service` on port
8443 with a bearer token.

To look at the metrics by hand:

```sh
kubectl create clusterrolebinding metrics-me --clusterrole=preview-env-operator-metrics-reader \
  --serviceaccount=preview-env-operator-system:preview-env-operator-controller-manager
TOKEN=$(kubectl create token preview-env-operator-controller-manager -n preview-env-operator-system)
kubectl port-forward -n preview-env-operator-system svc/preview-env-operator-controller-manager-metrics-service 8443 &
curl -sk -H "Authorization: Bearer $TOKEN" https://localhost:8443/metrics | grep ^previewenv_
```

## Dashboards

`grafana/` holds three dashboards generated by the Kubebuilder Grafana plugin. Import the JSON files into Grafana
and pick the Prometheus data source; each dashboard has `job` and `namespace` variables.

| File | Shows |
|---|---|
| `controller-runtime-metrics.json` | reconcile rate, errors, duration, work queue |
| `controller-resources-metrics.json` | the manager's CPU and memory |
| `custom-metrics/custom-metrics-dashboard.json` | one panel per `previewenv_*` metric |

The custom panels are generated from `grafana/custom-metrics/config.yaml`. To change them, edit that file and run
`bin/kubebuilder edit --plugins grafana.kubebuilder.io/v1-alpha`. The generated panels use `sum` for the phase
gauge, which is right for the default single replica.

## Logs

The manager writes structured logs with zap: readable key/value lines in development mode (the default), JSON with
`--zap-devel=false`. Each reconcile log line carries the PreviewEnv's namespace and name. Useful messages:

| Message | Meaning |
|---|---|
| `Starting manager` (`version`, `commit`) | the manager started; identifies the build |
| `Created Namespace` | provisioning started |
| `Changed PreviewEnv phase` (`from`, `to`) | every phase transition |
| `Deleting expired PreviewEnv` | TTL ran out with `Delete` |
| `Deleting PreviewEnv after its retention period` | retention ended |
| `Deleted HTTPRoute` | the preview lost its host or its Gateway |
| `Deleted Namespace` | cleanup started |
| `Namespace is still terminating; removing the finalizer anyway` | cleanup timed out |

```sh
kubectl logs -n preview-env-operator-system deploy/preview-env-operator-controller-manager -c manager -f
```

The webhooks log each request at verbosity 1 (`--zap-log-level=debug`).

## Useful queries

```promql
# Previews per phase (single replica; use max by (phase) with several)
sum by (phase) (previewenv_previews)

# 90th percentile time to Ready over the last day
histogram_quantile(0.9, sum by (le) (rate(previewenv_time_to_ready_seconds_bucket[1d])))

# Previews stuck in Failed
previewenv_previews{phase="Failed"} > 0

# Cleanups that had to give up on a namespace, last hour
increase(previewenv_cleanups_total{result="TimedOut"}[1h]) > 0

# Reconcile error ratio
sum(rate(controller_runtime_reconcile_errors_total{controller="previewenv"}[5m]))
  / sum(rate(controller_runtime_reconcile_total{controller="previewenv"}[5m]))
```

Good alert candidates: `Failed` previews for more than an hour, any `TimedOut` cleanup, a sustained reconcile error
ratio, and a growing work queue.
