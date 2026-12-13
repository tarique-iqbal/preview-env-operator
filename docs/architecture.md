# Architecture

How the operator is built: its components, what one reconcile does, how it tracks the objects it creates, and the
design decisions behind it. Back to the [README](../README.md).

- [Components](#components)
- [What a preview consists of](#what-a-preview-consists-of)
- [The reconcile loop](#the-reconcile-loop)
- [Watches and triggers](#watches-and-triggers)
- [Ownership: labels and annotations](#ownership-labels-and-annotations)
- [Naming](#naming)
- [Applying children](#applying-children)
- [The cache](#the-cache)
- [Startup](#startup)
- [Design decisions and trade-offs](#design-decisions-and-trade-offs)

## Components

The operator is a single binary, the **manager**, deployed as one Deployment in `preview-env-operator-system`. It
runs:

```
┌──────────────────────────── manager ─────────────────────────────┐
│ PreviewEnv controller   reconciles every PreviewEnv (v1beta1)    │
│ webhook server :9443    mutating + validating admission,         │
│                         v1alpha1 ⇄ v1beta1 conversion            │
│ metrics server :8443    Prometheus /metrics (HTTPS, authn/authz) │
│ health probes  :8081    /healthz, /readyz                        │
│ shared cache            PreviewEnvs + labeled children           │
└──────────────────────────────────────────────────────────────────┘
```

With `--leader-elect` (set in the default manifests) several replicas can run; only the leader reconciles. The
webhooks are served by every replica.

Outside the manager, the operator relies on:

| Dependency | Why |
|---|---|
| Gateway API CRDs (standard channel) | the operator creates HTTPRoutes; it refuses to start without them |
| A Gateway implementation and a shared Gateway | turns HTTPRoutes into real traffic (Envoy Gateway, Istio, Cilium, …) |
| cert-manager | certificates for the webhook server |
| A CNI that enforces NetworkPolicy | otherwise preview isolation is not enforced (kindnet, Calico, Cilium do) |

## What a preview consists of

One PreviewEnv in namespace `team-a` named `pr-1234` produces:

```
team-a/PreviewEnv pr-1234 ──────────────┐ finalizer previewenv.portfolio.dev/cleanup
                                        │
Namespace preview-team-a-pr-1234 ◄──────┘ Pod Security "restricted", label previewenv.portfolio.dev/preview=true
├── ResourceQuota  preview-quota          caps the whole namespace
├── NetworkPolicy  preview-isolation      ingress only from this namespace and the Gateway's
├── Deployment     app                    runs spec.image, spec.replicas pods
├── Service        app                    ClusterIP, spec.port → container port "http"
└── HTTPRoute      app                    spec.routing.host → Service app, attached to the Gateway
```

Every child lives in the **preview namespace**, not next to the PreviewEnv. Deleting the namespace deletes all of
them at once, which is how cleanup works. The exact contents of each object are in [Security](security.md) (quota,
policy, pod settings) and [Routing](routing.md#the-httproute) (route).

## The reconcile loop

Each reconcile reads the PreviewEnv and the world, and moves the world toward the spec. It is level-triggered: it
doesn't matter which event started it, the same state always produces the same actions.

```
get PreviewEnv (not found → done)
│
├─ being deleted? ─────────────► cleanup: delete namespace, wait, release finalizer      (lifecycle.md)
│
├─ add the finalizer, if missing                     before anything is created
│
├─ TTL ran out?
│     action Delete ───────────► delete the PreviewEnv; cleanup follows                  (lifecycle.md)
│     action ScaleToZero:
│        retention over? ──────► delete the PreviewEnv
│        otherwise              continue with replicas = 0, phase Expired
│
├─ over a preview cap? ────────► status Pending/LimitReached, create nothing, requeue 5m (lifecycle.md)
│
├─ namespace
│     missing ─────────────────► Create it (never apply; an existing one is never adopted)
│     not ours ────────────────► status Failed/NamespaceConflict, requeue 1m
│     ours, terminating ───────► requeue 5s, recreate once it's gone
│     ours ────────────────────► apply its labels
│
├─ server-side apply: ResourceQuota, NetworkPolicy, Deployment, Service
│     (the Deployment's answer gives available replicas and whether its status is current)
│
├─ routing
│     no Gateway ──────────────► delete the route, Failed/NoGateway
│     host held by an older ───► delete the route, Failed/HostConflict
│     otherwise ───────────────► apply the HTTPRoute, read the Gateway's answer           (routing.md)
│
├─ compute status; write it only if it changed
│     phase changed? → emit an Event, update metrics                                  (observability.md)
│
└─ requeue: at expiresAt; at the retention deadline if Expired; never if Expired without retention
```

Errors from the API server are returned to controller-runtime, which retries with exponential backoff. Reconciling
unchanged state makes no writes: applies of identical objects don't change them, and the status is compared before
it's written.

One PreviewEnv is reconciled at a time (controller-runtime's default of one worker), which keeps the cap and
host decisions simple.

## Watches and triggers

Owner references can't link objects across namespaces, so children are watched explicitly and mapped back to their
PreviewEnv through the owner annotation. Predicates drop events that can't change the outcome, so the operator's own
writes don't cause loops.

| Watched | Triggers a reconcile of | When |
|---|---|---|
| PreviewEnv | itself | create, spec change (`generation`), start of deletion; not status or metadata edits |
| PreviewEnv | other PreviewEnvs with the same host | it's deleted, its deletion starts, or its host changes |
| PreviewEnv | PreviewEnvs waiting with `LimitReached` | it's deleted or its deletion starts |
| Namespace | the owner | label change or start/end of deletion |
| Deployment | the owner | spec change, or `status.observedGeneration` / `availableReplicas` changed |
| HTTPRoute | the owner | spec change, or `status.parents` changed (the Gateway answered) |
| Service, ResourceQuota, NetworkPolicy | the owner | deletion, or a `generation` change (for types that track one) |

Time-based work isn't driven by events but by `RequeueAfter`:

| Situation | Requeue after |
|---|---|
| running preview | until `expiresAt` |
| Expired, with retention | until `expiresAt + --expired-retention` |
| Expired, retention `0` | never (until the spec changes) |
| waiting for a slot | 5 minutes, or until `expiresAt` if sooner |
| namespace conflict | 1 minute, or until `expiresAt` if sooner |
| namespace terminating (during cleanup or recreation) | 5 seconds |

A deleted child is recreated on the next reconcile, which its own delete event triggers.

## Ownership: labels and annotations

Every object the operator creates carries:

| Key | Kind | Value | Purpose |
|---|---|---|---|
| `app.kubernetes.io/managed-by` | label | `preview-env-operator` | cache filter; marks managed objects |
| `previewenv.portfolio.dev/owner-uid` | label | the PreviewEnv's UID | proves ownership; a namespace with another UID is never touched |
| `previewenv.portfolio.dev/owner` | annotation | `<namespace>/<name>` | maps events back to the PreviewEnv (an annotation, because it can exceed 63 characters) |

The preview namespace also carries `previewenv.portfolio.dev/preview: "true"`, which a Gateway's `allowedRoutes`
selector can match, and the Pod Security labels (`pod-security.kubernetes.io/enforce|warn|audit: restricted`).

Pods are selected by `app.kubernetes.io/name: preview-app`.

The UID, not the name, decides ownership. If a PreviewEnv is deleted and a new one with the same name created
before the old namespace is gone, the new one sees a namespace it doesn't own, waits for it to disappear
(`NamespaceConflict`, retried every minute), then creates its own.

## Naming

The preview namespace is `preview-<namespace>-<name>`. A namespace name must be a DNS label (≤ 63 characters, no
dots), so when the result is too long or contains a dot, the operator replaces dots with `-`, cuts the name to 54
characters and appends `-` and the first 8 hex characters of `sha256("<namespace>/<name>")`:

```
team-a/pr-1234                     → preview-team-a-pr-1234
team-a/release.v2                  → preview-team-a-release-v2-<hash8>
very-long-team/very-long-name-…    → preview-very-long-team-very-long-name-…(cut)-<hash8>
```

The hash keeps names unique when two long names share a prefix. The name is deterministic, so every reconcile finds
the same namespace. All children inside it have fixed names (`app`, `preview-quota`, `preview-isolation`).

## Applying children

Children are written with **server-side apply** (field manager `preview-env-operator`, forced ownership), using
typed apply configurations. The operator sends only the fields it cares about; the API server merges them, fills in
defaults and keeps fields owned by other managers, for example a `kubectl scale` would be reverted but an annotation
added by a human stays. Forced ownership means the operator wins conflicts on its own fields, so manual edits to
them are reverted on the next reconcile.

The namespace is the exception: it is created with `Create`, not apply. Apply would silently adopt an existing
namespace with the same name; `Create` fails instead, and that failure becomes a `NamespaceConflict`.

## The cache

Reads come from the manager's informer cache, not from the API server. The cache is restricted per type:

| Type | Cached |
|---|---|
| PreviewEnv | all |
| Namespace, Deployment, Service, ResourceQuota, NetworkPolicy, HTTPRoute | only objects labeled `app.kubernetes.io/managed-by=preview-env-operator` |

So the operator doesn't hold every Deployment in the cluster in memory. A consequence: an unlabeled namespace is
invisible to the cache, which is why namespace creation relies on `Create` failing rather than on a lookup.

A field index on `spec.routing.host` lets the webhook and the controller find PreviewEnvs by host without listing
all of them.

## Startup

The manager exits with an error when:

- the Gateway API CRDs (HTTPRoute) aren't installed;
- `--default-gateway` isn't `<namespace>/<name>` (checked when the webhooks are enabled);
- an `--allowed-image-registries` entry doesn't end with `/`, or an `--allowed-host-suffixes` entry isn't a DNS name
  (checked when the webhooks are enabled);
- `--max-previews`, `--max-previews-per-namespace` or `--expired-retention` is negative.

After a restart nothing is lost: all state is in the PreviewEnvs and their children, and the first sync of the
cache reconciles every PreviewEnv again.

## Design decisions and trade-offs

- **One namespace per preview, not one shared namespace.** A namespace is the unit Kubernetes already isolates:
  quotas, NetworkPolicies, Pod Security and RBAC all attach to it, and deleting it removes everything at once. The
  cost is that the operator needs cluster-wide permission to create and delete namespaces.
- **Labels, an annotation and a finalizer instead of owner references.** Owner references can't point across
  namespaces, or from a Namespace to a namespaced object. So the operator watches children by label, maps them back
  through an annotation, and cleans up through its finalizer: code that Kubernetes' garbage collector would
  otherwise provide.
- **Server-side apply for children.** It makes reconcile idempotent without read-compare-update code, and leaves
  fields owned by others alone. It still sends one request per child per reconcile, which is fine at preview scale.
- **CEL first, webhooks second.** Schema rules run inside the API server, need no running operator and can't be
  bypassed. Webhooks handle only what CEL can't see: operator flags and other objects.
- **The controller decides host conflicts and caps.** A webhook can't check atomically, because two creates can
  race. The controller applies deterministic rules (oldest first), so every reconcile reaches the same answer without
  locks.
- **Policy is operator flags, not API fields.** Caps, retention and allowlists are the cluster admin's decisions, not
  the preview author's, and keeping them out of the API avoids conversion code.
- **Fail fast without the Gateway API.** A preview without routing isn't useful, so the operator refuses to start
  rather than run half-working.
- **Kustomize for packaging.** Kustomize is what Kubebuilder generates and keeps in sync with the code; releases ship
  its output as a single `install.yaml`.
