# Lifecycle

What happens to a preview from creation to deletion: phases, TTL and expiry, retention, caps on active previews,
cleanup, and how the operator reacts when things are changed behind its back. Back to the [README](../README.md).

- [Phases](#phases)
- [Creation and provisioning](#creation-and-provisioning)
- [Updates](#updates)
- [Pausing](#pausing)
- [TTL and expiry](#ttl-and-expiry)
- [Retention of expired previews](#retention-of-expired-previews)
- [Caps on active previews](#caps-on-active-previews)
- [Deletion and cleanup](#deletion-and-cleanup)
- [Conflicts and outside changes](#conflicts-and-outside-changes)

## Phases

```
                 created
                    │
        over a cap? ├──────────────► Pending (LimitReached) ──── slot frees up ────┐
                    │                                                              │
                    ▼                                                              │
             Provisioning ◄────────────────────────────────────────────────────────┘
              │        ▲  pods lost / route pending again
  pods up and │        │
route accepted▼        │
                 Ready ┘
                    │
   TTL runs out     ├── action Delete ─────► PreviewEnv deleted ──► cleanup
                    └── action ScaleToZero ► Expired ── retention over ──► deleted ──► cleanup
                                               │
                                               └── TTL raised ──► Provisioning

 any time:  replicas 0 ─────────────────────► Pending (ScaledToZero)
            namespace / host conflict,
            no Gateway, route rejected ─────► Failed  (clears itself once the cause is gone)
```

The phase is recomputed from scratch on every reconcile, in this order of precedence:

1. waiting for a slot → `Pending` (`LimitReached`)
2. namespace conflict → `Failed` (`NamespaceConflict`)
3. TTL ran out (ScaleToZero) → `Expired`
4. no Gateway, host conflict, or the Gateway rejected the route → `Failed`
5. `replicas: 0` → `Pending` (`ScaledToZero`)
6. at least one pod available, Deployment status current, route accepted → `Ready`
7. otherwise → `Provisioning`

`Failed` isn't terminal: the operator keeps reconciling, and the preview recovers by itself once the cause is
removed. For example, when the older owner of a contested host is deleted, the waiting preview gets its route.

## Creation and provisioning

1. **Admission.** The CRD schema validates the object; the mutating webhook fills in `gatewayRef` and the PR and
   branch labels; the validating webhook checks allowlists and host uniqueness ([API](api.md#validation)).
2. **Finalizer.** The first reconcile adds `previewenv.portfolio.dev/cleanup` before creating anything, so nothing
   can be left behind if the PreviewEnv is deleted right away.
3. **Cap check.** If a cap is full, the preview waits ([below](#caps-on-active-previews)).
4. **Namespace.** `preview-<namespace>-<name>` is created. Event `Provisioned`: `Created namespace …`.
5. **Children.** ResourceQuota, NetworkPolicy, Deployment and Service are applied; status `Provisioning`,
   `QuotaApplied=True`.
6. **Route.** The HTTPRoute is applied and `RouteConfigured` is `Pending` until the Gateway answers.
7. **Ready.** When the Deployment reports an available pod for its current generation and the Gateway accepts the
   route, the phase becomes `Ready`, `status.url` is set and Event `Ready` is emitted. The time since creation is
   recorded in `previewenv_time_to_ready_seconds`.

Typical time to `Ready` is the image pull plus the app's start-up plus the Gateway's programming delay.

## Updates

Any spec change (a new `generation`) triggers a reconcile, which re-applies all children:

| Change | Effect |
|---|---|
| `image`, `env`, `configMapRefs`, `port` | the Deployment rolls out new pods; phase may go back to `Provisioning` until they're available |
| `replicas` | the Deployment scales; `0` pauses ([below](#pausing)) |
| `routing.host` | the HTTPRoute's hostname changes; the old host is released for other previews |
| `routing.gatewayRef` | the route moves to the other Gateway |
| `expiration.ttlSeconds` | `expiresAt` moves; an expired ScaleToZero preview comes back if the new TTL is in the future |
| `expiration.action` | applies at the next expiry |
| `source` | rejected: immutable |

`observedGeneration` in the status and in each condition tells which spec the status describes.

## Pausing

`replicas: 0` stops the pods but keeps the namespace, route and quota. The phase is `Pending` with reason
`ScaledToZero`, and the Gateway returns an error for the host because the route has no ready backends. Setting
`replicas` back resumes the preview. A paused preview still counts against the caps, and its TTL keeps running.

## TTL and expiry

The lifetime is `spec.expiration.ttlSeconds`, counted from `metadata.creationTimestamp`:

```
expiresAt = creationTimestamp + ttlSeconds          (default 3 days, 1 hour – 30 days)
```

`status.expiresAt` shows it, and `kubectl get pe` prints it as `EXPIRES`. The operator schedules a reconcile for
exactly that moment, so expiry doesn't depend on polling. Re-applying a PreviewEnv doesn't reset the TTL; only
changing `ttlSeconds` does, and it can move `expiresAt` in either direction.

What happens at `expiresAt` depends on `spec.expiration.action`:

| Action | Effect | Event | Metric |
|---|---|---|---|
| `Delete` (default) | the operator deletes the PreviewEnv; [cleanup](#deletion-and-cleanup) removes everything | `Expired` (Normal) | `previewenv_expirations_total{action="Delete"}` |
| `ScaleToZero` | the Deployment goes to 0 replicas; namespace, route and quota stay; phase `Expired` | `ScaledToZero` (Normal) | `previewenv_expirations_total{action="ScaleToZero"}` |

An `Expired` preview comes back when its TTL is raised past the current time: the Deployment scales up to
`spec.replicas` again and the phase returns to `Provisioning`.

## Retention of expired previews

A preview that expired with `ScaleToZero` would otherwise keep its namespace forever. `--expired-retention`
(default `168h`, 7 days) bounds that:

```
deleteAt = expiresAt + --expired-retention
```

- While `Expired`, the `Ready` condition's message says when the preview will be deleted, and the operator schedules
  a reconcile for `deleteAt`.
- At `deleteAt` the operator deletes the PreviewEnv (Event `RetentionEnded`,
  `previewenv_expirations_total{action="RetentionEnded"}`), and cleanup follows.
- `deleteAt` is recomputed on every reconcile, so raising the TTL moves it as well.
- `--expired-retention=0` keeps expired previews forever.
- Previews with action `Delete` are unaffected: they're deleted at `expiresAt`.

## Caps on active previews

Two flags limit how many previews exist at once:

| Flag | Counts previews |
|---|---|
| `--max-previews` | in the whole cluster |
| `--max-previews-per-namespace` | in the same namespace as the PreviewEnv (for example per team or repository) |

Both default to `0`, no limit. When both are set, a preview has to fit under both.

**What counts.** A preview is *active* once it has been provisioned (`status.namespace` is set) and while it isn't
being deleted. That includes `Failed` and `Expired` previews, because they still hold a namespace and its quota.
Previews waiting for a slot don't count.

**The admission rule.** Before creating the namespace, the operator computes:

```
active   = provisioned previews, not being deleted
waiting  = the rest, oldest first (creationTimestamp, then namespace/name)
admitted = all active previews + the first (cap − len(active)) waiting ones
```

- **Running previews are never torn down.** Lowering a cap below the current count only holds back new previews.
- **A waiting preview creates nothing.** It shows phase `Pending`, reason `LimitReached`, and a message such as
  `20 of 20 previews active in namespace team-a; waiting for one to be deleted`. Event `LimitReached` is emitted
  when it starts waiting.
- **Waiting previews are woken** when a preview is deleted or its deletion starts, and re-check every 5 minutes in
  case that event was missed or the cap was raised by restarting the operator. When admitted, provisioning proceeds
  normally (Event `Provisioned`).
- A waiting preview's TTL keeps running; if it expires with action `Delete` while waiting, it is deleted.

**Precision.** The counts come from the operator's cache. Right after a preview is admitted, its new status may not
be in the cache yet, so in a rare race the cap can be exceeded by one for a moment. The cap is a fair-use limit, not
a hard guarantee.

## Deletion and cleanup

Deleting a PreviewEnv (by a user, by the PR workflow, or by the operator at expiry) sets its `deletionTimestamp`.
The finalizer keeps the object until cleanup is done:

```
deletionTimestamp set
   │
   ├─ preview namespace not found, or not ours ─► release the finalizer          cleanups_total{result="Completed"}
   │
   ├─ namespace exists, ours ─► delete it (background propagation)              Event "Deleted"
   │                            poll every 5 s
   │      namespace gone ─────► release the finalizer                           cleanups_total{result="Completed"}
   │
   └─ still terminating after --cleanup-timeout (default 10m)
                              ─► release the finalizer anyway; Kubernetes       Event "CleanupTimeout" (Warning)
                                 keeps deleting the namespace                   cleanups_total{result="TimedOut"}
```

- Deleting the namespace deletes every child inside it, so there's no per-child cleanup.
- A namespace that doesn't carry this PreviewEnv's UID is never deleted, even during cleanup.
- The timeout counts from the PreviewEnv's `deletionTimestamp`. It exists so that a namespace stuck on someone
  else's finalizer can't block the PreviewEnv forever.
- As soon as deletion starts, the preview's host is released to the next PreviewEnv in line, and a waiting preview
  can take its slot.

## Conflicts and outside changes

| Situation | What the operator does |
|---|---|
| A namespace with the preview's name exists and isn't ours | phase `Failed`, reason `NamespaceConflict`, Event (Warning); the namespace is never changed; retried every minute, so the preview proceeds once the namespace is gone |
| Someone deletes the preview namespace | the operator waits while it terminates (polling every 5 s) and recreates it and all children |
| Someone deletes a child | its delete event triggers a reconcile, which recreates it |
| Someone edits a child | the operator's fields are re-applied: at once for the Deployment, NetworkPolicy and HTTPRoute (their spec changes trigger a reconcile), at the next reconcile for the others |
| Someone scales the Deployment | reverted to `spec.replicas` (or 0 when expired) |
| Someone changes the namespace's Pod Security or preview labels | re-applied |
| Someone removes the namespace's ownership labels | the namespace is no longer recognized as the preview's: `NamespaceConflict`, and it is never touched again, by design |
| Another PreviewEnv holds the host | `Failed`, reason `HostConflict`; pods keep running without a route; the host is handed over when the holder goes ([Routing](routing.md#host-conflicts)) |
| The Gateway rejects the route | `Failed`, reason `RouteRejected`; fixed by changing the host or the Gateway |
| The Gateway is deleted | once the Gateway implementation withdraws its answer, `RouteConfigured` goes back to `Pending` and the phase to `Provisioning` |
| No Gateway configured | `Failed`, reason `NoGateway` (no `gatewayRef` and no `--default-gateway`) |
| The operator is down | nothing changes; on restart every PreviewEnv is reconciled, overdue expiries and retentions are applied at once |
