# Security

What isolates previews from each other and from the rest of the cluster, how the operator protects existing
resources, and what the operator itself may do. Back to the [README](../README.md).

- [Threat model](#threat-model)
- [Namespace isolation](#namespace-isolation)
- [Workload hardening](#workload-hardening)
- [Resource limits](#resource-limits)
- [Network isolation](#network-isolation)
- [No Secrets through the API](#no-secrets-through-the-api)
- [Protecting existing resources](#protecting-existing-resources)
- [Admission policies](#admission-policies)
- [The operator's own permissions](#the-operators-own-permissions)
- [Who may create PreviewEnvs](#who-may-create-previewenvs)

## Threat model

A preview runs code from a pull request, which may be untrusted or simply buggy. The operator's job is to make sure
such code:

- can't escalate privileges on the node;
- can't use more than a bounded share of the cluster;
- can't reach other previews' pods, and can only be reached through the Gateway;
- can't read Secrets through the PreviewEnv API;
- can't make the operator modify or delete resources it doesn't own.

Securing the image itself, and the PR process that produces it, is out of scope.

## Namespace isolation

Every preview gets its own namespace, `preview-<namespace>-<name>`. Kubernetes' isolation mechanisms all attach to
namespaces: quotas, NetworkPolicies, Pod Security admission and RBAC. Deleting the namespace removes everything the
preview had.

## Workload hardening

Each preview namespace is labeled for the **`restricted` Pod Security Standard**, enforced, warned and audited:

```
pod-security.kubernetes.io/enforce: restricted
pod-security.kubernetes.io/warn:    restricted
pod-security.kubernetes.io/audit:   restricted
```

The API server itself rejects any pod in the namespace that doesn't meet it, including pods created by hand. The
preview Deployment is built to pass it:

| Setting | Value |
|---|---|
| `runAsNonRoot` | `true`: the image must run as a non-root user (`nginx` fails, `nginxinc/nginx-unprivileged` works) |
| `seccompProfile` | `RuntimeDefault` |
| `allowPrivilegeEscalation` | `false` |
| `capabilities` | drop `ALL` |
| `automountServiceAccountToken` | `false`: the app gets no Kubernetes API credentials |
| readiness probe | TCP on the app's port |

An image that runs as root starts no pods: the Deployment reports the Pod Security violation, and the preview stays
`Provisioning` with `0 of 1 replicas available`.

## Resource limits

A **ResourceQuota** `preview-quota` caps each preview namespace as a whole:

| Resource | Hard limit |
|---|---|
| `requests.cpu` | 2 |
| `requests.memory` | 4Gi |
| `limits.cpu` | 4 |
| `limits.memory` | 8Gi |
| `pods` | 20 |

The app container has requests of 100m CPU and 128Mi memory, and limits of 500m CPU and 512Mi memory. With at most
10 replicas, a preview stays within the quota. The quota also bounds pods created by other means in the namespace.

The number of previews can be capped too, cluster-wide and per namespace (see
[Lifecycle](lifecycle.md#caps-on-active-previews)). Together, the caps and the quota bound the total a set of
previews can consume.

## Network isolation

A **NetworkPolicy** `preview-isolation` selects every pod in the preview namespace and allows **ingress** only from:

1. pods in the same namespace;
2. pods in the Gateway's namespace;
3. pods in the namespaces listed in `--allowed-ingress-namespaces`.

```yaml
spec:
  podSelector: {}
  policyTypes: [Ingress]
  ingress:
    - from: [{podSelector: {}}]
    - from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: gateway-system}}}]
    - from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: envoy-gateway-system}}}]  # from the flag
```

So previews can't reach each other, and other workloads can't reach a preview directly; public traffic only enters
through the Gateway. The end-to-end test checks this: a direct request from another namespace to the preview's
Service doesn't connect, while the same request through the Gateway succeeds.

- **Egress isn't restricted**, so a preview can call external APIs and in-cluster services. Restrict it with your
  own policies if needed.
- **NetworkPolicies need a CNI that enforces them.** On a CNI that doesn't (for example flannel alone), the policy
  is accepted but has no effect.

## No Secrets through the API

`spec.env` only accepts plain `name`/`value` pairs, with no `valueFrom`, and `spec.configMapRefs` only references
ConfigMaps. A PreviewEnv therefore can't be used to mount or read Secrets, and whoever may create PreviewEnvs doesn't
gain access to Secrets. The pods also get no service account token.

## Protecting existing resources

The operator only touches what it created, which it proves through the `previewenv.portfolio.dev/owner-uid` label:

- **The namespace is created with `Create`, never apply.** If a namespace with the preview's name already exists,
  creation fails and the preview reports `Failed` with reason `NamespaceConflict`. The existing namespace is never
  adopted, changed or deleted, not even when the PreviewEnv is deleted.
- **Ownership is by UID, not by name.** A namespace left over from an earlier PreviewEnv with the same name belongs
  to the old UID, so the new PreviewEnv waits instead of reusing it.
- **The cache only holds labeled objects**, so the operator doesn't even see unrelated Deployments or Services.
- **Cleanup deletes only the preview namespace**, and only if it carries the PreviewEnv's UID.

## Admission policies

The validating webhook enforces two optional allowlists, configured by the cluster admin:

| Flag | Effect |
|---|---|
| `--allowed-image-registries=ghcr.io/my-org/,registry.example.com/` | images must start with one of the prefixes; each must end with `/`, so `ghcr.io/my-org/` can't match `ghcr.io/my-org-evil/` |
| `--allowed-host-suffixes=preview.example.com` | hosts must be subdomains of one of the domains, so previews can't claim hosts outside the preview domain |

On update, a check runs only when its field changes, so tightening a list doesn't block edits to existing previews.
Images without a tag or with `latest` are accepted with a warning, because a mutable tag makes previews
non-reproducible.

Both webhooks use `failurePolicy: Fail`: if the operator's webhook server is down, PreviewEnvs can't be created or
updated, rather than being admitted unchecked.

## The operator's own permissions

The manager's ClusterRole (generated from `+kubebuilder:rbac` markers into `config/rbac/role.yaml`) allows:

| API group | Resources | Verbs |
|---|---|---|
| core | namespaces, services, resourcequotas | create, delete, get, list, patch, update, watch |
| apps | deployments | create, delete, get, list, patch, update, watch |
| networking.k8s.io | networkpolicies | create, delete, get, list, patch, update, watch |
| gateway.networking.k8s.io | httproutes | create, delete, get, list, patch, update, watch |
| apps.portfolio.dev | previewenvs | create, delete, get, list, patch, update, watch |
| apps.portfolio.dev | previewenvs/status | get, patch, update |
| apps.portfolio.dev | previewenvs/finalizers | update |
| events.k8s.io | events | create, patch |

It has no access to Secrets, pods or ConfigMaps. Creating and deleting namespaces is cluster-wide by nature, which
is why namespace safety above matters.

The manager pod itself runs as non-root with a read-only root filesystem, no privilege escalation and all
capabilities dropped. Its metrics endpoint is HTTPS and requires a token authorized to `get` the `/metrics`
non-resource URL. The `config/network-policy/` manifests (off by default) restrict traffic to the manager's metrics
and webhook ports.

## Who may create PreviewEnvs

Creating a PreviewEnv means running an arbitrary image in the cluster, inside the limits above. Grant it like you
would grant creating Deployments: with a Role per team namespace. The deployment includes the ClusterRoles
`preview-env-operator-previewenv-editor-role`, `…-viewer-role` and `…-admin-role`, which can be bound per
namespace with a RoleBinding.

For CI, [`examples/github-actions/rbac.yaml`](../examples/github-actions/rbac.yaml) shows a least-privilege
ServiceAccount: it may only manage PreviewEnvs (and read Events) in one namespace, and can't read Secrets or pods.
The end-to-end test checks those permissions with `kubectl auth can-i`.
