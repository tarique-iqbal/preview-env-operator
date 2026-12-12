# Routing

How a preview gets its public URL through the Gateway API, how host conflicts are resolved, and what the cluster
needs for it. Back to the [README](../README.md).

- [Overview](#overview)
- [Cluster setup](#cluster-setup)
- [The HTTPRoute](#the-httproute)
- [RouteConfigured: reading the Gateway's answer](#routeconfigured-reading-the-gateways-answer)
- [The URL](#the-url)
- [Host conflicts](#host-conflicts)
- [NetworkPolicy and the Gateway's proxies](#networkpolicy-and-the-gateways-proxies)
- [Troubleshooting](#troubleshooting)

## Overview

The operator doesn't run a proxy or a load balancer. It writes one HTTPRoute per preview and attaches it to a
**shared Gateway** that the cluster admin provides. The Gateway implementation turns routes into proxy
configuration:

```
https://pr-1234.preview.example.com
   │  wildcard DNS *.preview.example.com → Gateway address
   ▼
Gateway gateway-system/preview          listener *.preview.example.com, TLS with a wildcard certificate
   │  proxies run by the Gateway implementation (Envoy Gateway, Istio, Cilium, …)
   │  match Host header → HTTPRoute
   ▼
HTTPRoute preview-team-a-pr-1234/app    hostnames: [pr-1234.preview.example.com]
   ▼
Service app :8080 ──► pods of Deployment app
```

## Cluster setup

1. **Install the Gateway API CRDs, standard channel**, at v1.6 or later (the operator is built against v1.6). The
   operator refuses to start without the HTTPRoute CRD:

   ```
   Gateway API CRDs are not installed; install them before starting the operator
   ```

2. **Install a Gateway implementation.** Any conformant one works. The end-to-end test uses Envoy Gateway v1.10.

3. **Create a shared Gateway** whose listener accepts routes from preview namespaces. The operator labels every
   preview namespace `previewenv.portfolio.dev/preview: "true"`, so the listener can admit exactly those:

   ```yaml
   apiVersion: gateway.networking.k8s.io/v1
   kind: Gateway
   metadata:
     name: preview
     namespace: gateway-system
   spec:
     gatewayClassName: <your-gateway-class>
     listeners:
       - name: https
         protocol: HTTPS
         port: 443
         hostname: "*.preview.example.com"
         tls:
           certificateRefs:
             - name: preview-wildcard-tls
         allowedRoutes:
           namespaces:
             from: Selector
             selector:
               matchLabels:
                 previewenv.portfolio.dev/preview: "true"
   ```

4. **Point a wildcard DNS record** for the preview domain at the Gateway's address.

5. **Tell the operator about the Gateway**, either for all previews with `--default-gateway=gateway-system/preview`,
   or per preview with `spec.routing.gatewayRef`. Restrict hosts to the preview domain with
   `--allowed-host-suffixes=preview.example.com`.

6. **If the Gateway's proxies don't run in the Gateway's namespace**, admit their namespace through the preview
   NetworkPolicy (see [below](#networkpolicy-and-the-gateways-proxies)).

Several Gateways can coexist: each preview attaches to the Gateway its `gatewayRef` names.

## The HTTPRoute

Each preview gets exactly one route, `app` in the preview namespace:

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: app
  namespace: preview-team-a-pr-1234
  labels:
    app.kubernetes.io/managed-by: preview-env-operator
    previewenv.portfolio.dev/owner-uid: <uid>
  annotations:
    previewenv.portfolio.dev/owner: team-a/pr-1234
spec:
  parentRefs:
    - group: gateway.networking.k8s.io
      kind: Gateway
      name: preview
      namespace: gateway-system
  hostnames:
    - pr-1234.preview.example.com
  rules:
    - backendRefs:
        - name: app
          port: 8080
```

The single rule sends every path to the preview's Service. The route is server-side applied like the other
children, so manual changes to these fields are reverted. When the preview has no Gateway or loses its host, the
operator deletes the route.

## RouteConfigured: reading the Gateway's answer

The Gateway implementation reports on the route in `status.parents`, one entry per parent Gateway. The operator
reads only the entry for the preview's own Gateway, and only if that answer is for the route's current
`generation`:

| Gateway's answer | `RouteConfigured` | Phase |
|---|---|---|
| no entry yet, or an answer for an older generation | False, `Pending` | `Provisioning` |
| `Accepted=False` | False, the Gateway's reason (e.g. `NotAllowedByListeners`, `NoMatchingListenerHostname`) | `Failed` (`RouteRejected`) |
| `Accepted=True`, `ResolvedRefs=False` | False, the Gateway's reason (e.g. `BackendNotFound`) | `Provisioning` |
| `Accepted=True` | True, `Accepted` | `Ready` once pods are available |

A rejected route is `Failed` because it won't fix itself: the host or the Gateway must change. An unresolved backend
is usually transient while the Service is created, so it stays `Provisioning`.

Changes to `status.parents` trigger a reconcile, so the preview reacts as soon as the Gateway answers.

## The URL

`status.url` is `https://<host>`, set only while `RouteConfigured` is True and cleared otherwise. It is always
`https`, because TLS is expected to end at the shared Gateway with a wildcard certificate. The operator doesn't
manage certificates or DNS.

## Host conflicts

A host belongs to at most one PreviewEnv in the cluster, across all namespaces. Two mechanisms enforce that:

1. **At admission**, the validating webhook rejects a create, or an update that changes the host, when another
   PreviewEnv already uses it:

   ```
   spec.routing.host: Forbidden: host "pr-1234.preview.example.com" is already used by PreviewEnv team-a/pr-1234
   ```

   The webhook reads the operator's cache, so two creates that race each other can both pass. And objects created
   while the webhook was disabled weren't checked at all.

2. **In the controller**, which has the final say. For every host, the **owner** is the oldest PreviewEnv using it
   that isn't being deleted (by `creationTimestamp`, ties broken by `namespace/name`). Every reconcile of every
   contender computes the same owner, so no locking is needed.

   - The owner gets the HTTPRoute.
   - Every other contender gets no route: phase `Failed`, reason `HostConflict`, message
     `host … is used by PreviewEnv <ns>/<name>`, and a Warning Event. Its namespace and pods keep running.
   - When the owner is deleted, starts being deleted, or moves to another host, the other contenders are
     reconciled at once, and the next oldest takes over the host.

Because the owner is decided by age, a newer PreviewEnv can never take over a working preview's host.

## NetworkPolicy and the Gateway's proxies

Each preview namespace has a NetworkPolicy `preview-isolation` that allows ingress only from:

- pods in the preview namespace itself;
- pods in the Gateway's namespace (`spec.routing.gatewayRef.namespace`);
- pods in each namespace listed in `--allowed-ingress-namespaces`.

Everything else, including other previews, can't reach the preview's pods. That works out of the box when the
Gateway implementation runs its proxies in the Gateway's namespace, as Istio and Cilium do by default. **Envoy
Gateway** runs its proxies in its own namespace (`envoy-gateway-system`) by default, so add it:

```
--allowed-ingress-namespaces=envoy-gateway-system
```

The end-to-end test uses exactly this setup: the Gateway lives in `gateway-system`, Envoy's proxies in
`envoy-gateway-system`, and the routing test only passes because the flag admits them.

If your monitoring probes previews from inside the cluster, add its namespace too. More on the policy in
[Security](security.md#network-isolation).

## Troubleshooting

| Symptom | Look at | Likely cause |
|---|---|---|
| `Failed`, `NoGateway` | `spec.routing.gatewayRef` | no `gatewayRef` and no `--default-gateway`, or the webhooks are disabled so the default was never filled in |
| `RouteConfigured` stuck at `Pending` | `kubectl get gateway -A`, the HTTPRoute's `status.parents` | the Gateway doesn't exist, its class has no controller, or it isn't programmed |
| `Failed`, `RouteRejected` / `NotAllowedByListeners` | the listener's `allowedRoutes` | the listener doesn't admit the preview namespace; match the `previewenv.portfolio.dev/preview` label |
| `Failed`, `RouteRejected` / `NoMatchingListenerHostname` | the listener's `hostname` | the host isn't under the listener's wildcard |
| `Failed`, `HostConflict` | the condition message | another PreviewEnv owns the host; pick another host or delete the other preview |
| `Ready`, but requests time out | the NetworkPolicy, the proxies' namespace | the proxies run outside the Gateway's namespace; use `--allowed-ingress-namespaces` |
| `Ready`, but 404 from the Gateway | DNS, the Host header | the request doesn't carry the preview's host |

```sh
kubectl get pe pr-1234 -o jsonpath='{range .status.conditions[*]}{.type}={.status} {.reason}: {.message}{"\n"}{end}'
kubectl get httproute app -n preview-team-a-pr-1234 -o yaml
kubectl events -n team-a --for previewenv/pr-1234
```
