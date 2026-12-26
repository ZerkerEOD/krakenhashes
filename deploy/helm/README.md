# KrakenHashes on Kubernetes (Helm)

Two charts deploy KrakenHashes on Kubernetes:

| Chart | What it runs |
|-------|--------------|
| [`krakenhashes-server`](./krakenhashes-server) | The combined backend + nginx + frontend (one active pod) and the database wiring (bring-your-own or CloudNativePG). |
| [`krakenhashes-agent`](./krakenhashes-agent) | GPU cracking agents: a DaemonSet on tagged nodes (stable identity) and/or an autoscalable ephemeral Deployment. |

> **Design note — single active backend.** The KrakenHashes backend is a deliberate
> singleton: a Postgres advisory lock refuses a second instance, and the scheduler
> dispatches to an in-memory agent hub. This chart runs **one** backend with fast
> Kubernetes failover (active/passive). It does **not** attempt active/active backend
> HA. The database tier **can** be made HA independently (CloudNativePG). Scaling and
> autoscaling apply to **agents**, not the backend.

> **These charts are versioned with the application and are not published to a Helm/OCI
> registry** (no `helm repo add`). Deploy from a checkout of the repo, using the copy that
> **matches the server image you run** (`git checkout v<version>`), and `git pull` before an
> upgrade. The commands below are run from this `deploy/helm/` directory (chart paths like
> `./krakenhashes-server`); from the repo root use `deploy/helm/krakenhashes-server` instead.
> Each chart's `values.yaml`
> ([server](./krakenhashes-server/values.yaml) · [agent](./krakenhashes-agent/values.yaml)) is
> the canonical, always-current reference for every value and default.

---

## Prerequisites

- Kubernetes 1.27+ and Helm 3.12+ (tested with Helm 4).
- A storage class for the server's data/config PVCs (`ReadWriteOnce` is fine).
- **GPU nodes** with a device plugin:
  - NVIDIA: the [NVIDIA device plugin](https://github.com/NVIDIA/k8s-device-plugin) (`nvidia.com/gpu`).
  - AMD: the [AMD GPU device plugin](https://github.com/ROCm/k8s-device-plugin) (`amd.com/gpu`), or direct `/dev/kfd`+`/dev/dri` mounts.
- Optional, only if you enable the matching feature:
  - [CloudNativePG operator](https://cloudnative-pg.io) — for `postgresql.mode=cloudnativepg`.
  - [KEDA](https://keda.sh) — for ephemeral-agent autoscaling.
  - [cert-manager](https://cert-manager.io) — for a real browser cert on the UI Ingress.

---

## 1. Install the server

### Option A — bring-your-own Postgres (default, migration-safe)

```bash
helm install kh ./krakenhashes-server \
  --namespace krakenhashes --create-namespace \
  --set postgresql.mode=external \
  --set postgresql.external.host=my-postgres.db.svc.cluster.local \
  --set postgresql.external.database=krakenhashes \
  --set postgresql.external.user=krakenhashes \
  --set postgresql.external.password='CHANGE_ME' \
  --set secrets.jwtSecret="$(openssl rand -base64 48)" \
  --set secrets.encryptionKey="$(openssl rand -base64 32)"
```

### Option B — CloudNativePG (HA Postgres)

Install the operator first, then:

```bash
helm install kh ./krakenhashes-server \
  --namespace krakenhashes --create-namespace \
  --set postgresql.mode=cloudnativepg \
  --set postgresql.cloudnativepg.instances=3 \
  --set secrets.jwtSecret="$(openssl rand -base64 48)" \
  --set secrets.encryptionKey="$(openssl rand -base64 32)"
```

The chart creates a `Cluster` (and optional `ScheduledBackup`); the backend reads
`DB_*` from the operator-managed `<release>-db-app` Secret and the `<release>-db-rw`
Service automatically.

### Certificate SANs (self-signed mode)

In self-signed mode (the default, which **keeps per-agent mTLS**) the server's cert must
carry every name an agent dials. The chart **auto-seeds the agent Service DNS names** into
the first certificate (via `KH_ADDITIONAL_DNS_NAMES`), so **in-cluster agents work out of
the box**. You only need to add a name the chart cannot know at install time, typically an
**off-cluster/VPN address**:

1. At install, prefer `--set config.additionalDnsNames={vpn.example.internal}` (and
   `--set config.additionalIpAddresses={10.0.0.5}` for private IPs; public IPs are rejected).
2. Or after first boot: UI → **Admin → Settings → Server Certificate**, add the name, and
   reissue the leaf (the CA is never regenerated, so agents keep trusting it).

### Browser TLS for the UI

Keep the backend in self-signed mode and terminate the **browser** cert at an Ingress
with cert-manager:

```bash
helm upgrade kh ./krakenhashes-server --namespace krakenhashes --reuse-values \
  --set ingress.enabled=true \
  --set ingress.host=krakenhashes.example.local \
  --set ingress.className=nginx \
  --set ingress.tls.certManagerClusterIssuer=letsencrypt-internal
```

The Ingress terminates browser TLS; the hop to the pod's nginx stays self-signed
(`backend-protocol: HTTPS`). **Never** route the agent port (31337) through the Ingress —
mTLS client certs must reach the backend directly (that is why it is a separate Service).

---

## 2. Install agents

Create one **continuous** (reusable) voucher in **Admin → Agents → Vouchers** — this is
the "persistent key" the whole fleet enrolls with.

### Tagged nodes (stable identity, no row churn)

```bash
# Label the GPU nodes you want to run agents on:
kubectl label node gpu-node-1 krakenhashes.io/agent=true

helm install agents ./krakenhashes-agent \
  --namespace krakenhashes \
  --set backend.host=kh-krakenhashes-server-agent.krakenhashes.svc.cluster.local \
  --set enrollment.claimCode='YOUR-CONTINUOUS-VOUCHER' \
  --set gpu.vendor=nvidia
```

Each labelled node runs one agent whose identity persists on a node-local `hostPath`, so
pod restarts/image rolls reuse the same agent (no accumulating agent rows).
Remove a node from the pool: `kubectl label node gpu-node-1 krakenhashes.io/agent-`.

### Ephemeral / autoscaled pool (burst, scale-to-zero)

```bash
helm upgrade agents ./krakenhashes-agent --namespace krakenhashes --reuse-values \
  --set ephemeral.enabled=true \
  --set ephemeral.autoscaling.enabled=true \
  --set ephemeral.autoscaling.maxReplicas=20 \
  --set ephemeral.autoscaling.prometheus.serverAddress=http://prometheus.monitoring.svc:9090
```

Requires KEDA. Scales on the backend demand signal (see **Autoscaling** below). Ephemeral
pods each register a fresh agent row — run the backend stale-agent reaper to clean them up.

### AMD GPUs

```bash
--set gpu.vendor=amd --set image.repository=zerkereod/krakenhashes-agent-amd
# With the AMD device plugin:  --set gpu.resourceName=amd.com/gpu --set gpu.amdMountDevices=false
# Without it (direct devices): leave gpu.amdMountDevices=true (runs the pod privileged)
```

### Off-cluster / VPN agents (hybrid)

In-cluster agents reach the backend on the cluster network (no VPN; isolate with
`networkPolicy.enabled=true`). **Off-cluster** agents must honor the mandatory-VPN design:

```bash
--set vpn.enabled=true --set vpn.provider=tailscale \
--set vpn.sidecarImage=tailscale/tailscale:latest \
--set vpn.authKeySecret=tailscale-authkey
```

A sidecar joins the VPN and exposes a local SOCKS5 proxy; the agent routes through it.
Point `backend.host` at the backend's VPN address (and expose the server `-agent` Service
as a `LoadBalancer` on a private/VPN address).

---

## 3. Migrating from docker-compose (non-disruptive)

Goal: move to Kubernetes **without re-enrolling agents or losing stored secrets**. Preserve
these four things and existing agents reconnect automatically (the CA is pinned; mTLS certs
stay valid) and encrypted secrets stay decryptable.

### 3.1 Quiesce and export from the running compose host

Stop the compose app (the `krakenhashes` service) first: it keeps new writes from being lost at
cutover and releases the Postgres advisory lock so the Helm backend can become active (two
backends cannot hold it).

```bash
docker compose stop krakenhashes   # quiesce before cutover

# CA/server/client certs from the config dir (/etc/krakenhashes on the host, e.g. ./config):
ls config/certs   # ca.crt ca.key server.crt server.key client.crt client.key

# Secrets: JWT_SECRET from .env; the encryption key is KH_ENCRYPTION_KEY (or legacy
# SSO_ENCRYPTION_KEY) if set in .env, otherwise config/secrets/encryption.key. Carry over
# whichever is ACTUALLY in use, or stored SSO/cloud/VPN secrets become undecryptable.
grep -E '^(JWT_SECRET|KH_ENCRYPTION_KEY|SSO_ENCRYPTION_KEY)=' .env
cat config/secrets/encryption.key 2>/dev/null

# Data dir (wordlists, rules, binaries, hashlists, potfile, branding) — always:
tar czf kh-data.tgz -C ./data .

# Database dump — ONLY when migrating to a separate/fresh DB (NOT when reusing yours):
pg_dump -Fc -h <db> -U krakenhashes krakenhashes > kh.dump
```

### 3.2 Create the Kubernetes secrets

```bash
kubectl create namespace krakenhashes

# App secrets — REUSE the existing values (keeps sessions + decrypts stored secrets)
kubectl -n krakenhashes create secret generic kh-app \
  --from-literal=JWT_SECRET="$OLD_JWT_SECRET" \
  --from-literal=KH_ENCRYPTION_KEY="$OLD_ENCRYPTION_KEY"

# TLS carry-over — all six files so the server ADOPTS the existing CA (no re-enrollment)
kubectl -n krakenhashes create secret generic kh-tls \
  --from-file=ca.crt=config/certs/ca.crt \
  --from-file=ca.key=config/certs/ca.key \
  --from-file=server.crt=config/certs/server.crt \
  --from-file=server.key=config/certs/server.key \
  --from-file=client.crt=config/certs/client.crt \
  --from-file=client.key=config/certs/client.key

# DB password
kubectl -n krakenhashes create secret generic kh-db \
  --from-literal=DB_PASSWORD="$OLD_DB_PASSWORD"
```

### 3.3 Restore the database

Reusing your current Postgres (recommended)? Point `postgresql.mode=external` at it and
**restore nothing** — the data is already there. Migrating to a fresh DB (including a
CloudNativePG cluster)? `pg_restore` the dump into the **empty** target before the app starts:

```bash
pg_restore -h <db> -U krakenhashes -d krakenhashes --clean --if-exists kh.dump
```

> **Danger:** `--clean` DROPS existing objects before restoring. Never run it against the
> database you are reusing — it wipes live data.

### 3.4 Install, reusing the carried-over material

```bash
helm install kh ./krakenhashes-server --namespace krakenhashes \
  --set secrets.existingSecret=kh-app \
  --set tls.existingSecret=kh-tls \
  --set postgresql.mode=external \
  --set postgresql.external.host=<db-host> \
  --set postgresql.external.existingSecret=kh-db
```

Then load the data dir into the data PVC and restart the backend so it rebuilds the potfile
bloom filter from the restored data (it is built once at startup):

```bash
# Wait for the server pod to come up before copying into it (the pod name below does
# not resolve until the rollout has created a running pod):
kubectl -n krakenhashes rollout status deploy/kh-krakenhashes-server --timeout=600s

POD=$(kubectl -n krakenhashes get pod -l app.kubernetes.io/name=krakenhashes-server -o name)
kubectl -n krakenhashes cp kh-data.tgz "${POD#pod/}:/tmp/kh-data.tgz" -c krakenhashes
kubectl -n krakenhashes exec "$POD" -c krakenhashes -- sh -c 'tar xzf /tmp/kh-data.tgz -C /var/lib/krakenhashes && rm /tmp/kh-data.tgz'
kubectl -n krakenhashes rollout restart deploy/kh-krakenhashes-server
```

Existing agents reconnect after a brief cutover gap — their dial address is already in the
carried-over cert, so keep the backend reachable there.

> **Reusing an existing database?** The certificate SAN list lives in the database and is
> authoritative once the database exists, so the chart's auto-seed of the agent Service DNS name
> only runs on a **fresh** database — on a reused one the old SAN list carries over unchanged.
> New **in-cluster** agents dial the new `<release>-agent.<namespace>.svc.cluster.local` name,
> which is not in that list yet. In **Admin → Settings → Server Certificate**, **add** the new
> name (and any new VPN/off-cluster address) **without removing** the addresses the current
> fleet already dials, then reissue the leaf (the CA is never regenerated). Keep both the old
> and new addresses so nothing drops during cutover.

---

## 4. Autoscaling (agents)

KEDA scales the ephemeral agent Deployment on a backend **demand** signal:

- **Prometheus trigger (recommended):** enable the backend metrics endpoint on the server
  chart (`--set metrics.enabled=true`) and scrape the `krakenhashes_agents_desired` gauge
  (= `max(0, jobs_starving − idle_onprem)`). KEDA scales the burst pool to it, and to zero
  when it reaches 0. Companion gauges: `krakenhashes_agents_connected`,
  `krakenhashes_jobs_starving`, `krakenhashes_agents_idle_onprem`.
- **PostgreSQL trigger (fallback, no metrics endpoint):** a read-only query that approximates
  pending work. Lower fidelity and coupled to the schema.

Ephemeral pods each register a fresh agent row; the backend's **stale-agent reaper** deletes
them once their heartbeat lapses (`KH_EPHEMERAL_REAP_AFTER`, default 15m). Stable DaemonSet
agents are never reaped.

Pair KEDA (pods) with Cluster Autoscaler / Karpenter (GPU nodes) so unschedulable agent
pods bring up new GPU nodes and release them when idle.

---

## Validating changes to these charts

```bash
helm lint ./krakenhashes-server ./krakenhashes-agent
helm template kh ./krakenhashes-server --set postgresql.external.host=pg \
  --set postgresql.external.password=x --set secrets.jwtSecret=y | kubeconform -ignore-missing-schemas -strict -summary
helm template a ./krakenhashes-agent --set backend.host=h --set enrollment.claimCode=c | kubeconform -ignore-missing-schemas -strict -summary
```
