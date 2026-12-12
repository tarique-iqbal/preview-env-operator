# API reference

The `PreviewEnv` custom resource, its fields, its status, and how it is validated and converted between versions.
Back to the [README](../README.md).

- [Resource](#resource)
- [Spec](#spec)
- [Status](#status)
- [Labels the operator adds](#labels-the-operator-adds)
- [Validation](#validation)
- [API versions and conversion](#api-versions-and-conversion)

## Resource

| | |
|---|---|
| Group | `apps.portfolio.dev` |
| Kind | `PreviewEnv` (list: `PreviewEnvList`) |
| Scope | namespaced |
| Versions | `v1beta1` (served, stored), `v1alpha1` (served, deprecated) |
| Short names | `pe`, `preview` |
| Subresources | `status` |

`kubectl get pe` prints `PHASE`, `URL`, `EXPIRES` and `AGE`; `-o wide` adds `IMAGE`. `kubectl explain pe.spec`
shows the field documentation from the CRD.

A complete example:

```yaml
apiVersion: apps.portfolio.dev/v1beta1
kind: PreviewEnv
metadata:
  name: pr-1234
  namespace: team-a
spec:
  source:
    prNumber: 1234
    branch: feature/login
  image: ghcr.io/example/app:sha-abc123
  replicas: 1
  port: 8080
  expiration:
    ttlSeconds: 86400        # 1 day
    action: Delete
  routing:
    host: pr-1234.preview.example.com
    gatewayRef:              # optional when the operator has --default-gateway
      name: preview
      namespace: gateway-system
  env:
    - name: FEATURE_LOGIN
      value: "on"
  configMapRefs:
    - name: app-config
```

## Spec

| Field | Type | Required | Default | Rules |
|---|---|---|---|---|
| `source` | object | yes | | at least one of `branch`, `prNumber`; **immutable** after creation |
| `source.branch` | string | | | 1–200 characters from `A-Z a-z 0-9 . _ / -` |
| `source.prNumber` | int32 | | | ≥ 1 |
| `image` | string | yes | | 1–512 characters, no whitespace |
| `replicas` | int32 | | `1` | 0–10; `0` pauses the preview |
| `port` | int32 | | `8080` | 1–65535 |
| `expiration.ttlSeconds` | int32 | | `259200` (3 days) | 3600 (1 hour) to 2592000 (30 days) |
| `expiration.action` | enum | | `Delete` | `Delete` or `ScaleToZero` |
| `routing.host` | string | yes | | lowercase DNS name, ≤ 253 characters, each label ≤ 63, no wildcard, no trailing dot |
| `routing.gatewayRef.name` | string | yes, if `gatewayRef` is set | | 1–253 characters |
| `routing.gatewayRef.namespace` | string | | the operator's default Gateway namespace | 1–63 characters |
| `env[]` | list | | | ≤ 64 entries, unique `name` |
| `env[].name` | string | yes | | C identifier (`^[A-Za-z_][A-Za-z0-9_]*$`), ≤ 128 characters |
| `env[].value` | string | | | ≤ 4096 characters |
| `configMapRefs[]` | list | | | ≤ 16 entries, unique `name` |
| `configMapRefs[].name` | string | yes | | 1–253 characters |

What each field does:

- **`source`** records which change the preview is for. It is immutable because it identifies the preview: create a
  new PreviewEnv for a different PR. The defaulting webhook copies it into [labels](#labels-the-operator-adds).
- **`image`** runs as the only container of the preview Deployment. A tag or a digest that changes per commit makes
  each push roll out; the validating webhook warns about `latest` and missing tags. The image must run as a non-root
  user, because preview namespaces enforce the `restricted` Pod Security Standard
  (see [Security](security.md#workload-hardening)).
- **`replicas`** is the Deployment's replica count. `0` stops the pods but keeps everything else; the phase becomes
  `Pending` with reason `ScaledToZero`.
- **`port`** is both the container port and the Service port. The readiness probe is a TCP check on it.
- **`expiration`** sets the lifetime. The TTL counts from the PreviewEnv's `creationTimestamp`; changing
  `ttlSeconds` later moves the expiry time in both directions. See [Lifecycle](lifecycle.md#ttl-and-expiry).
- **`routing.host`** is the public hostname. Two PreviewEnvs can't share a host, cluster-wide.
  See [Routing](routing.md#host-conflicts).
- **`routing.gatewayRef`** selects the Gateway the preview's HTTPRoute attaches to. When omitted, the defaulting
  webhook fills in `--default-gateway`; a `gatewayRef` without `namespace` gets the default Gateway's namespace.
- **`env`** holds plain, non-secret variables. There is no `valueFrom`: references to Secrets are deliberately not
  supported, so a PreviewEnv can't be used to read Secrets.
- **`configMapRefs`** names ConfigMaps whose keys become environment variables (`envFrom`). The ConfigMaps must
  exist in the **preview namespace** (`status.namespace`); the operator doesn't create or copy them.

## Status

The status is written by the operator only, through the status subresource, and only when something changed.

| Field | Meaning |
|---|---|
| `phase` | `Pending`, `Provisioning`, `Ready`, `Expired` or `Failed` (see below) |
| `url` | `https://<host>`, set only while the route is accepted by the Gateway |
| `namespace` | the preview namespace, set once the preview is provisioned; empty while waiting or on a namespace conflict |
| `expiresAt` | `creationTimestamp + ttlSeconds` |
| `observedGeneration` | the `metadata.generation` this status was computed for |
| `conditions` | `Ready`, `RouteConfigured`, `QuotaApplied` (standard `metav1.Condition`) |

### Phases

| Phase | When |
|---|---|
| `Pending` | waiting for a free slot under a preview cap (`LimitReached`), or `replicas: 0` (`ScaledToZero`) |
| `Provisioning` | children are applied; pods aren't available yet or the Gateway hasn't accepted the route |
| `Ready` | at least one pod is available, the Deployment status is current, and the route is accepted |
| `Expired` | the TTL ran out with action `ScaleToZero`; pods are stopped, everything else is kept |
| `Failed` | needs a human: namespace conflict, host conflict, no Gateway, or the Gateway rejected the route |

A newly created PreviewEnv has no phase until its first reconcile. [Lifecycle](lifecycle.md#phases) shows the
transitions.

### Conditions and reasons

**`Ready`**: is the preview usable?

| Status | Reason | Meaning |
|---|---|---|
| True | `Available` | pods available and route accepted |
| False | `Progressing` | pods or route not ready yet; the message says which (`0 of 1 replicas available; …`) |
| False | `ScaledToZero` | `spec.replicas` is 0 |
| False | `Expired` | TTL ran out with `ScaleToZero`; the message gives the deletion time if retention is on |
| False | `LimitReached` | waiting for a slot: `2 of 2 previews active in namespace team-a; waiting for one to be deleted` |
| False | `NamespaceConflict` | the preview namespace exists and doesn't belong to this PreviewEnv |
| False | `HostConflict` | an older PreviewEnv holds the host |
| False | `NoGateway` | no `gatewayRef` and no operator default |
| False | `RouteRejected` | the Gateway rejected the HTTPRoute |

**`RouteConfigured`**: did the Gateway accept the route?

| Status | Reason | Meaning |
|---|---|---|
| True | `Accepted` | the Gateway accepted the route for this host |
| False / Unknown | `Pending` | the Gateway hasn't answered for the current route generation |
| False | `NoGateway`, `HostConflict` | no route was created |
| False | the Gateway's reason, e.g. `NotAllowedByListeners`, `NoMatchingListenerHostname` | the Gateway rejected the route (phase `Failed`) |
| False | the Gateway's `ResolvedRefs` reason, e.g. `BackendNotFound` | accepted, but the backend couldn't be resolved (not `Failed`) |
| False | `LimitReached`, `NamespaceConflict` | nothing was provisioned |

**`QuotaApplied`**: is the ResourceQuota in place?

| Status | Reason | Meaning |
|---|---|---|
| True | `Applied` | `ResourceQuota preview-quota is applied` |
| False | `LimitReached`, `NamespaceConflict` | nothing was provisioned |

Every condition carries `observedGeneration`. `lastTransitionTime` only changes when the condition's status changes.

## Labels the operator adds

The defaulting webhook keeps two labels on every PreviewEnv in step with `spec.source`, so previews can be selected
by PR or branch:

| Label | Value |
|---|---|
| `previewenv.portfolio.dev/pr-number` | `spec.source.prNumber`; removed when unset |
| `previewenv.portfolio.dev/branch` | `spec.source.branch` made label-safe: other characters become `-`, cut to 63, trimmed to alphanumeric ends; removed when unset |

```sh
kubectl get pe -A -l previewenv.portfolio.dev/pr-number=1234
```

Labels and annotations on the objects the operator creates are described in
[Architecture](architecture.md#ownership-labels-and-annotations).

## Validation

A PreviewEnv passes three layers when it is created or updated:

1. **CRD schema (OpenAPI and CEL)**, enforced by the API server itself, even when the operator isn't running. All
   the rules in the [Spec](#spec) table, including `source` immutability (`self == oldSelf`), "at least one of
   branch or prNumber", the host pattern and the TTL range, live here.
2. **Mutating webhook** (`failurePolicy: Fail`): fills in `routing.gatewayRef` from `--default-gateway`, and sets the
   PR and branch labels.
3. **Validating webhook** (`failurePolicy: Fail`) for what CEL can't see, because it depends on operator flags or on
   other objects:

   | Check | Result |
   |---|---|
   | `image` must start with one of `--allowed-image-registries` (when set) | rejected |
   | `routing.host` must be a subdomain of one of `--allowed-host-suffixes` (when set); the suffix itself is not allowed | rejected |
   | `routing.host` already used by another PreviewEnv, in any namespace | rejected: `host "…" is already used by PreviewEnv ns/name` |
   | `image` has no tag, or the tag `latest`, and no digest | accepted with a warning |

   On update, a check runs only if its field changed. Tightening an allowlist therefore doesn't block edits to
   existing previews that were valid before.

   The host check reads the operator's cache, so two creates racing each other can both pass. The controller is the
   final authority and resolves that case (see [Routing](routing.md#host-conflicts)).

Both webhooks are served by the operator and need cert-manager for their certificates. When the operator runs with
`ENABLE_WEBHOOKS=false` (for example `make run` without certificates), only the CRD schema applies and
`--default-gateway` has no effect.

## API versions and conversion

- **`v1beta1`** is the current version, the storage version and the hub of conversion. The controller works on it
  only.
- **`v1alpha1`** is deprecated but still served: kubectl prints
  `apps.portfolio.dev/v1alpha1 PreviewEnv is deprecated; use apps.portfolio.dev/v1beta1`. It has a flat spec.

| v1alpha1 | v1beta1 |
|---|---|
| `branch`, `prNumber` | `source.branch`, `source.prNumber` |
| `image`, `replicas` | `image`, `replicas` |
| `ttlSeconds` | `expiration.ttlSeconds` |
| `ingressHost` | `routing.host` |
| `envVars` (map) | `env` (list) |
| `configMaps` (list of names) | `configMapRefs` |
| — | `port`, `expiration.action`, `routing.gatewayRef` |

The status has the same shape in both versions.

**Conversion is lossless in both directions.** The conversion webhook translates between the versions whenever a
client reads or writes `v1alpha1`. Fields that `v1alpha1` can't express (`port`, `expiration.action`,
`routing.gatewayRef`, and the order of `env` when it isn't sorted by name) are stored in the annotation
`previewenv.portfolio.dev/conversion-data` while an object is handled as `v1alpha1`, and restored when it's written
back. Editing a preview through `v1alpha1` therefore doesn't reset them. A fuzz test round-trips random objects in
both directions, and envtest checks conversion through the real webhook.
