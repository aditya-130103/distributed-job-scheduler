# Ingress and network flow

This document explains the current local Kubernetes path. The deployment uses
Traefik, HTTPS, dedicated namespaces and Calico NetworkPolicies. For commands and
hosted configuration, use the [Kubernetes guide](KUBERNETES.md).

## Browser path

```mermaid
flowchart LR
    Browser -->|HTTPS 8443| Tunnel[kubectl port-forward]
    Tunnel --> Traefik[Traefik in scheduler-system]
    Traefik -->|dashboard host| Frontend[Next.js frontend]
    Traefik -->|identity host| Keycloak[Keycloak]
    Frontend -->|Fixed internal API URL| API[Go API]
    API --> PostgreSQL
    API --> Redis
```

The local hostnames are derived from the selected namespace:

- `dashboard.<namespace>.127.0.0.1.sslip.io` routes to the frontend.
- `identity.<namespace>.127.0.0.1.sslip.io` routes to Keycloak.

An existing kind cluster may not map ports 80/443 to the host. In that case the
documented port-forward exposes Traefik on host ports 8443/8088 without recreating
the cluster:

```bash
kubectl --context kind-multi-node-cluster -n scheduler-system \
  port-forward service/traefik 8443:443 8088:80 --address=127.0.0.1
```

The browser uses the HTTPS URL on port 8443. The certificate is signed by the
local CA at `.local/k8s/ca/ca.crt`; trust that CA explicitly. The HTTP listener is
not the normal application entry point.

## What is and is not exposed

| Component | Browser ingress | Internal access |
| --- | --- | --- |
| Frontend | HTTPS dashboard host | API through a fixed ClusterIP address |
| Keycloak | HTTPS identity host | API back-channel over verified HTTPS |
| API | No direct public ingress | Frontend, workers, notifier and stores as allowed |
| PostgreSQL / Redis | None | Explicit application paths only |
| Prometheus / Loki | None | Operator port-forward only |

Application clients call `/api/jobs` on the dashboard origin. Next.js forwards a
small allowlist of routes and methods to the fixed Go API. It does not accept a
caller-selected upstream.

## Network isolation

The application namespace starts from default deny. Policies permit only the
required frontend/API/store/identity/monitoring paths. Workloads run with the
restricted Pod Security profile, no service-account token and a read-only root
filesystem. Calico was tested with both allowed and denied probes.

HTTP jobs and callbacks need two approvals:

1. The scheduler execution policy approves the origin and validates resolved IPs.
2. NetworkPolicy permits traffic to the reviewed address range and port.

An application key or team role does not grant permission to change either
boundary. Kubernetes NetworkPolicy works at address/port level; it does not
validate HTTP hostnames, signatures or redirect behavior.

## Hosted difference

The repository does not install the local Traefik controller into a hosted
cluster. A hosted operator supplies ingress, public DNS, trusted certificates and
the controller selectors allowed by the frontend policy. External stores, the
identity provider and approved receivers also need explicit egress rules. A
rendered hosted profile is configuration validation, not evidence of a cloud
rollout or high availability.
