# Kubernetes Deployment (Helm)

KrakenHashes ships two Helm charts under `deploy/helm/`:

| Chart | Purpose |
|-------|---------|
| `krakenhashes-server` | The combined backend + nginx + frontend (one active pod) and the database wiring. |
| `krakenhashes-agent` | GPU cracking agents — see [Agent Kubernetes Deployment](../../agent-guide/kubernetes-deployment.md). |

This page covers the **server** chart. For moving an existing docker-compose install,
read [Migrating to Helm](helm-migration.md) first.

## When to use this

Use the Helm deployment when you want Kubernetes to manage the server lifecycle, an HA
database, and especially **autoscaled, tagged-node agents**. For a single-host install,
[Docker Compose](docker-compose.md) remains simpler.

!!! warning "The backend is single-active by design"
    The KrakenHashes backend is a deliberate singleton — a Postgres advisory lock refuses
    a second instance, and the scheduler dispatches to an in-memory agent hub. The chart
    runs **one** backend (`replicas: 1`, `strategy: Recreate`) with fast Kubernetes
    failover (active/passive). It does **not** support active/active backend HA. The
    **database** can be made HA independently (CloudNativePG), and **agents** scale and
    autoscale freely.

## Prerequisites

- Kubernetes 1.27+ and Helm 3.12+ (tested with Helm 4).
- A `ReadWriteOnce` storage class for the server's data/config volumes.
- Optional, per feature:
    - [CloudNativePG operator](https://cloudnative-pg.io) — for `postgresql.mode=cloudnativepg`.
    - [cert-manager](https://cert-manager.io) — for a trusted browser cert on the UI Ingress.
    - [KEDA](https://keda.sh) + Prometheus — for agent autoscaling.

## Get the charts

The Helm charts live **in the KrakenHashes repository** under
[`deploy/helm/`](https://github.com/ZerkerEOD/krakenhashes/tree/master/deploy/helm). They are
versioned with the application and are **not** published to a Helm/OCI registry, so there is no
`helm repo add` — you deploy from a checkout of the repo. Always use the copy that **matches the
server image you are running**, and pull the latest before an upgrade:

```bash
git clone https://github.com/ZerkerEOD/krakenhashes.git
cd krakenhashes
git checkout v3.3.1   # the release tag matching your server image; omit to track the latest dev
# Run every helm command on this page from the repo root — the chart paths
# (deploy/helm/krakenhashes-server) are relative to it. For an upgrade, `git pull` first.
```

!!! tip "Canonical values reference"
    The complete, always-current list of every value and its default is each chart's
    `values.yaml` in the repo — treat it as the reference:
    [server `values.yaml`](https://github.com/ZerkerEOD/krakenhashes/blob/master/deploy/helm/krakenhashes-server/values.yaml)
    ·
    [agent `values.yaml`](https://github.com/ZerkerEOD/krakenhashes/blob/master/deploy/helm/krakenhashes-agent/values.yaml).
    View them for the version you checked out with `helm show values deploy/helm/krakenhashes-server`.

## Required secrets

Generate and keep these stable for the life of the install:

```bash
openssl rand -base64 48   # JWT_SECRET
openssl rand -base64 32   # KH_ENCRYPTION_KEY  (losing it makes stored SSO/cloud/VPN secrets undecryptable)
```

## Install — bring-your-own Postgres (default)

```bash
helm install kh deploy/helm/krakenhashes-server \
  --namespace krakenhashes --create-namespace \
  --set postgresql.mode=external \
  --set postgresql.external.host=my-postgres.db.svc.cluster.local \
  --set postgresql.external.database=krakenhashes \
  --set postgresql.external.user=krakenhashes \
  --set postgresql.external.password='CHANGE_ME' \
  --set secrets.jwtSecret="$(openssl rand -base64 48)" \
  --set secrets.encryptionKey="$(openssl rand -base64 32)"
```

## Install — CloudNativePG (HA Postgres)

Install the CNPG operator first, then:

```bash
helm install kh deploy/helm/krakenhashes-server \
  --namespace krakenhashes --create-namespace \
  --set postgresql.mode=cloudnativepg \
  --set postgresql.cloudnativepg.instances=3 \
  --set secrets.jwtSecret="$(openssl rand -base64 48)" \
  --set secrets.encryptionKey="$(openssl rand -base64 32)"
```

The chart renders a CNPG `Cluster` (and optional `ScheduledBackup`); the backend reads
`DB_*` from the operator-managed `<release>-db-app` Secret and the `<release>-db-rw`
Service automatically.

## Networking & TLS

The chart exposes two Services:

| Service | Ports | Purpose |
|---------|-------|---------|
| `<release>-ui` | 443 | Browser UI (front with an Ingress). |
| `<release>-agent` | 31337, 1337 | Agent WSS/mTLS (31337) **and** plain-HTTP CA bootstrap/renew (1337). Agents use both via one host. |

!!! danger "Never terminate the agent port's TLS at an L7 Ingress"
    Agents connect to `<release>-agent:31337` directly. In self-signed mode they present a
    per-agent client certificate (mTLS) that must reach the backend listener unmodified.
    Routing it through an Ingress that terminates TLS breaks mTLS. Expose it as a ClusterIP
    (in-cluster agents) or a LoadBalancer on a **private/VPN** address (off-cluster agents).

**TLS modes** (`config.tlsMode`):

- `self-signed` (default) — **keeps per-agent mTLS**. The backend runs its own CA that
  agents pin. Front the browser UI with an Ingress + cert-manager so users get a trusted
  cert; the hop from Ingress to the pod's nginx stays self-signed.
- `provided` / `certbot` — supply/obtain a server cert, but **per-agent mTLS is disabled**
  (agents fall back to API-key auth). Not recommended if you want mTLS.

### UI Ingress (cert-manager)

```bash
helm upgrade kh deploy/helm/krakenhashes-server -n krakenhashes --reuse-values \
  --set ingress.enabled=true \
  --set ingress.host=krakenhashes.example.local \
  --set ingress.className=nginx \
  --set ingress.tls.certManagerClusterIssuer=letsencrypt-internal
```

!!! note "Add the agent address to the certificate SANs after first boot"
    In self-signed mode the server seeds its first certificate's SANs from the **pod's**
    hostname/IP. Agents dial the Service name, which isn't in that cert yet, so the TLS
    handshake fails until you add it: **Admin → Settings → Server Certificate** → add
    `<release>-agent.<namespace>.svc.cluster.local` (and any private/VPN address off-cluster
    agents use), then reissue the leaf. Public IPs are rejected by design.

## Storage

| Volume | Mount | Default | Notes |
|--------|-------|---------|-------|
| data | `/var/lib/krakenhashes` | 50Gi RWO | wordlists, rules, binaries, hashlists, potfile, branding |
| config | `/etc/krakenhashes` | 1Gi RWO | certs, generated config, encryption key file (if not set via Secret) |
| share (optional) | `/var/lib/krakenhashes-share` | RWX claim | bulk wordlist/rule corpus; enable the `share` backend in Admin → Settings → Storage |

## Autoscaling metrics

To drive agent autoscaling, enable the backend's Prometheus endpoint:

```bash
--set metrics.enabled=true
# optional, with the Prometheus Operator:
--set metrics.serviceMonitor.enabled=true
```

This exposes, on a dedicated unauthenticated listener (default `:9090`, Service
`<release>-metrics`):

| Metric | Meaning |
|--------|---------|
| `krakenhashes_agents_desired` | Additional agents wanted now = `max(0, jobs_starving − idle_onprem)`. KEDA scale target for a burst pool; `0` ⇒ scale to zero. |
| `krakenhashes_agents_connected` | Agents currently connected. |
| `krakenhashes_jobs_starving` | Distinct jobs wanting another agent and below `max_agents`. |
| `krakenhashes_agents_idle_onprem` | On-prem agents left idle after allocation. |

!!! note
    These gauges are served only by a backend image built from this deployment's code. On an
    older image the `/metrics` endpoint will not carry them; the agent chart's **PostgreSQL
    trigger** is the autoscaling fallback until you are on an image that serves them.

See [Agent Kubernetes Deployment](../../agent-guide/kubernetes-deployment.md) for the KEDA
`ScaledObject` side, including [how autoscaling works](../../agent-guide/kubernetes-deployment.md#how-autoscaling-works).

## Restricting access (NetworkPolicy)

```bash
--set networkPolicy.enabled=true \
--set 'networkPolicy.agentNamespaceSelector.matchLabels.kubernetes\.io/metadata\.name=krakenhashes'
```

The value must sit under `matchLabels` (it renders into a `namespaceSelector`), and the whole
`--set` argument must be single-quoted so the shell keeps the `\.` escapes for Helm. Allows the
agent/bootstrap ports only from the selected agent pods/namespaces (plus any
`networkPolicy.allowedCidrs`), and keeps the UI (and metrics, if enabled) reachable.

!!! warning
    If you enable `networkPolicy` but leave the selectors and `allowedCidrs` empty, the chart
    restricts the agent ports to pods in the server's **own namespace**. Do not rely on a
    malformed selector (e.g. missing `matchLabels`): the API server may drop it and widen access.

## Upgrades

```bash
helm upgrade kh deploy/helm/krakenhashes-server -n krakenhashes --reuse-values \
  --set image.tag=<new-version>
```

`Recreate` strategy stops the old pod before the new one starts, so the advisory lock never
contends. Migrations are applied by the backend on startup.

## Verifying

```bash
kubectl -n krakenhashes rollout status deploy/kh-krakenhashes-server
# Backend binds :31337 only after the potfile bloom filter loads — allow a few minutes.
kubectl -n krakenhashes logs deploy/kh-krakenhashes-server -c krakenhashes | grep "Starting HTTPS server"
```
