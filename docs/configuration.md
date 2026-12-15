# Configuration

Every manager flag, what it changes, and how to set it. Back to the [README](../README.md).

- [Setting flags](#setting-flags)
- [Preview policy](#preview-policy)
- [Admission](#admission)
- [Lifecycle](#lifecycle)
- [Standard flags](#standard-flags)
- [Environment variables](#environment-variables)
- [Examples](#examples)

Operator policy is the cluster admin's decision, so it is set through manager flags, not in the PreviewEnv API. A
preview author can't override any of it.

## Setting flags

**Installed from a release:** keep the flags in a Kustomize overlay on top of the release's `install.yaml`, so they
survive upgrades. `kubectl edit` works too, but applying a newer `install.yaml` resets the Deployment's arguments.

```yaml
# kustomization.yaml
apiVersion: kustomize.config.k8s.io/v1beta1
kind: Kustomization
resources:
  - https://github.com/tarique-iqbal/preview-env-operator/releases/download/v0.1.0/install.yaml
patches:
  - target:
      kind: Deployment
      name: preview-env-operator-controller-manager
    patch: |-
      - op: add
        path: /spec/template/spec/containers/0/args/-
        value: --default-gateway=gateway-system/preview
      - op: add
        path: /spec/template/spec/containers/0/args/-
        value: --allowed-host-suffixes=preview.example.com
```

Apply it with `kubectl apply -k .`. To upgrade, change the version in the URL and apply again.

**Deployed from source:** add flags to the manager container's `args` in `config/manager/manager.yaml` (or a
Kustomize patch), then deploy:

```yaml
containers:
  - name: manager
    args:
      - --leader-elect
      - --health-probe-bind-address=:8081
      - --default-gateway=gateway-system/preview
      - --allowed-host-suffixes=preview.example.com
      - --max-previews-per-namespace=20
```

To run locally with flags, call the binary instead of `make run`:
`go run ./cmd/main.go --default-gateway=gateway-system/preview`.
`--help` lists every flag. Flags are read once at startup; changing one needs a restart of the manager, after which
every PreviewEnv is reconciled with the new values.

## Preview policy

| Flag | Default | Meaning |
|---|---|---|
| `--default-gateway` | none | Gateway for PreviewEnvs without `spec.routing.gatewayRef`, as `<namespace>/<name>`. Also the namespace for a `gatewayRef` without one. |
| `--allowed-ingress-namespaces` | none | Comma-separated namespaces whose pods may reach previews, besides the Gateway's namespace |
| `--max-previews` | `0` (no limit) | Active previews in the whole cluster; more wait in `Pending` |
| `--max-previews-per-namespace` | `0` (no limit) | Active previews per PreviewEnv namespace; more wait in `Pending` |

- **`--default-gateway`** is applied by the mutating webhook when a PreviewEnv is created or updated, so the value is
  written into the object. Changing the flag later doesn't move existing previews; it applies to objects admitted
  afterwards. Without webhooks, it has no effect. Format errors stop the manager at startup.
- **`--allowed-ingress-namespaces`** goes into every preview's NetworkPolicy. Use it when the Gateway implementation
  runs its proxies outside the Gateway's namespace (Envoy Gateway: `envoy-gateway-system`), or for in-cluster
  monitoring. Details in [Routing](routing.md#networkpolicy-and-the-gateways-proxies).
- **The caps** are explained in [Lifecycle](lifecycle.md#caps-on-active-previews). Lowering a cap never stops
  running previews.

## Admission

| Flag | Default | Meaning |
|---|---|---|
| `--allowed-image-registries` | all | Comma-separated image prefixes, each ending in `/`, that `spec.image` must start with |
| `--allowed-host-suffixes` | all | Comma-separated domains; `spec.routing.host` must be a subdomain of one of them |

Both are checked by the validating webhook on create, and on update only when the field changes. An entry in
`--allowed-image-registries` without a trailing `/` stops the manager at startup, because `ghcr.io/org` would also
match `ghcr.io/org-other/…`. See [Security](security.md#admission-policies).

## Lifecycle

| Flag | Default | Meaning |
|---|---|---|
| `--expired-retention` | `168h` (7 days) | How long a preview that expired with `ScaleToZero` is kept before it's deleted; `0` keeps it forever |
| `--cleanup-timeout` | `10m` | How long deletion waits for the preview namespace to disappear before it releases the finalizer anyway |

Durations use Go syntax: `90m`, `24h`, `720h`. Negative values for the caps or the retention stop the manager at
startup. See [Lifecycle](lifecycle.md#retention-of-expired-previews) and
[Lifecycle](lifecycle.md#deletion-and-cleanup).

## Standard flags

These come from the Kubebuilder scaffold:

| Flag | Default | Meaning |
|---|---|---|
| `--leader-elect` | `false` (`true` in the manifests) | Leader election, so only one replica reconciles |
| `--metrics-bind-address` | `0` (off; `:8443` in the manifests) | Address of the metrics endpoint |
| `--metrics-secure` | `true` | Serve metrics over HTTPS with authentication and authorization |
| `--metrics-cert-path`, `--metrics-cert-name`, `--metrics-cert-key` | none, `tls.crt`, `tls.key` | Certificate for the metrics server; self-signed when unset |
| `--health-probe-bind-address` | `:8081` | Address of `/healthz` and `/readyz` |
| `--webhook-cert-path`, `--webhook-cert-name`, `--webhook-cert-key` | none, `tls.crt`, `tls.key` | Certificate for the webhook server (mounted from cert-manager in the manifests) |
| `--webhook-port` | `9443` | Webhook server port |
| `--enable-http2` | `false` | HTTP/2 for the metrics and webhook servers; off because of the HTTP/2 Rapid Reset CVEs |
| `--zap-log-level`, `--zap-devel`, `--zap-encoder`, … | development mode | Logging; `--zap-log-level=debug` (or `=2`) shows the webhooks' per-request logs |

## Environment variables

| Variable | Effect |
|---|---|
| `ENABLE_WEBHOOKS=false` | Don't register the webhooks. Useful for `make run` without certificates. Only the CRD schema validates PreviewEnvs then, and `--default-gateway`, the allowlists and the host check at admission are skipped. |
| `KUBECONFIG` | Cluster to use outside a pod (`make run`) |

## Examples

**Envoy Gateway in its default mode, one shared Gateway:**

```
--default-gateway=gateway-system/preview
--allowed-ingress-namespaces=envoy-gateway-system
--allowed-host-suffixes=preview.example.com
```

**A shared cluster with several teams:**

```
--default-gateway=gateway-system/preview
--allowed-image-registries=ghcr.io/my-org/
--allowed-host-suffixes=preview.example.com
--max-previews=100
--max-previews-per-namespace=15
--expired-retention=72h
```
