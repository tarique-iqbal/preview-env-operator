# Preview environments from GitHub Actions

`preview.yml` gives every pull request of an application its own preview, served by preview-env-operator:

```
PR #42 opened or pushed ──► build ghcr.io/<owner>/<repo>:sha-<commit>
                            apply PreviewEnv pr-42 (host pr-42.<your preview domain>)
                            wait for phase Ready
                            comment on the PR: "Preview: https://pr-42.<your preview domain>"
PR #42 merged or closed ──► delete PreviewEnv pr-42; the operator removes its namespace
```

The workflow lives in your **application** repository. It needs a cluster that runs the operator, with a Gateway
for the preview domain and a wildcard DNS record pointing at it. See [Routing](../../docs/routing.md#cluster-setup).

## Setup

1. **Create the workflow's identity** (cluster admin, once):

   ```sh
   kubectl apply -f rbac.yaml
   ```

   It creates the namespace `previews` and a ServiceAccount `preview-deployer` there, which may only manage
   PreviewEnvs in that namespace. It can't read Secrets, list pods or touch the preview namespaces: the operator
   does that with its own permissions.

2. **Build a kubeconfig for it and store it as a secret** in the app repository, named `PREVIEW_KUBECONFIG`
   (Settings → Secrets and variables → Actions):

   ```sh
   server=$(kubectl config view --minify -o jsonpath='{.clusters[0].cluster.server}')
   ca=$(kubectl get secret preview-deployer-token -n previews -o jsonpath='{.data.ca\.crt}')
   token=$(kubectl get secret preview-deployer-token -n previews -o jsonpath='{.data.token}' | base64 -d)
   cat > preview-kubeconfig.yaml <<EOF
   apiVersion: v1
   kind: Config
   clusters:
     - name: previews
       cluster: {server: "$server", certificate-authority-data: "$ca"}
   users:
     - name: preview-deployer
       user: {token: "$token"}
   contexts:
     - name: previews
       context: {cluster: previews, user: preview-deployer, namespace: previews}
   current-context: previews
   EOF
   gh secret set PREVIEW_KUBECONFIG < preview-kubeconfig.yaml && rm preview-kubeconfig.yaml
   ```

   The GitHub runner must be able to reach the API server.

   **Prefer OIDC where your cloud offers it** (EKS, GKE, AKS): GitHub's OIDC token is exchanged for short-lived
   cluster credentials, and no long-lived token is stored anywhere. Replace the "Configure cluster access" steps
   with your provider's login action and bind the same Role to the federated identity.

3. **Set two repository variables** (Settings → Secrets and variables → Actions → Variables):

   | Variable | Example | Meaning |
   |---|---|---|
   | `PREVIEW_NAMESPACE` | `previews` | where the PreviewEnvs are created; must match `rbac.yaml` |
   | `PREVIEW_DOMAIN` | `preview.example.com` | hosts become `pr-<number>.<domain>` |

   If the operator runs with `--allowed-host-suffixes`, the domain must be one of them.

4. **Copy `preview.yml`** to `.github/workflows/preview.yml` in the app repository, and adjust `port` (8080) and
   the build `context` to your app. The image must run as a non-root user, because previews enforce the
   `restricted` Pod Security Standard.

## How it behaves

- **Every push rolls out a new image.** The image tag is the commit SHA, so each push changes `spec.image`.
- **One comment per PR.** The comment starts with a hidden marker, and each run updates it instead of adding a new
  one.
- **Pull requests from forks are built but not deployed.** GitHub gives fork PRs no secrets and a read-only token.
  The workflow deliberately uses `pull_request`, not `pull_request_target`, which would run a fork's code with your
  secrets.
- **Long-running PRs:** the TTL (7 days) counts from the first deploy, and later pushes don't reset it. A PR open
  longer than that loses its preview at expiry, and the next push creates it again.
- **If the cleanup job never runs**, the TTL deletes the preview anyway.
- **Branch names are sanitized** to the characters the CRD allows, so an unusual branch name can't break the
  manifest.

## Troubleshooting

When a preview doesn't become Ready within 5 minutes, the job prints the PreviewEnv's conditions and Events. The
`Ready` reason tells you what to do:

| Reason | Meaning |
|---|---|
| `Progressing` | pods aren't available yet: check the image, its port and its logs |
| `LimitReached` | the operator's preview cap is full; the preview starts when another one is deleted |
| `HostConflict` | another PreviewEnv already holds the host |
| `NoGateway` | no Gateway configured: the operator needs `--default-gateway`, or set `spec.routing.gatewayRef` |
| `RouteRejected` | the Gateway refused the route, e.g. the host isn't under its listener's hostname |
| `NamespaceConflict` | a namespace with the preview's name exists and doesn't belong to this PreviewEnv |
