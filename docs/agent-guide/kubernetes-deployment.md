# Kubernetes Agent Deployment (Helm)

The `krakenhashes-agent` chart runs GPU cracking agents on Kubernetes in two ways, either or
both:

| Pool | Workload | Use for |
|------|----------|---------|
| **Stable** | DaemonSet on tagged nodes | Fixed GPU machines you add/remove by labeling nodes. Identity persists per node — **no agent-row churn**. |
| **Ephemeral** | Deployment (optionally KEDA-autoscaled) | Burst capacity that scales up on demand and to zero when idle. |

The chart is installable standalone against any reachable backend — the same cluster as the
server, or a different one.

## Prerequisites

- A reachable `krakenhashes-server` (its `-agent` Service), see [Kubernetes Deployment](../getting-started/deployment/kubernetes.md).
- A GPU device plugin on the GPU nodes:
    - NVIDIA: [NVIDIA device plugin](https://github.com/NVIDIA/k8s-device-plugin) → `nvidia.com/gpu`.
    - AMD: [AMD GPU device plugin](https://github.com/ROCm/k8s-device-plugin) → `amd.com/gpu`.
- A **continuous** voucher: create it in **Admin → Agents → Vouchers** and mark it
  continuous (reusable). This one code enrolls the whole fleet.
- For autoscaling: [KEDA](https://keda.sh) and a Prometheus that scrapes the backend
  metrics (enable `metrics.enabled=true` on the server chart).

## Connecting to the backend

The agent uses a single host for both the WSS port and the plain-HTTP CA-bootstrap port, so
both resolve to the server's `-agent` Service:

```yaml
backend:
  host: krakenhashes-server-agent.krakenhashes.svc.cluster.local
  port: 31337       # WSS / mTLS
  httpPort: 1337    # CA fetch + cert renew
  useTLS: true
```

!!! note "Certificate SANs"
    In self-signed mode the server must list the address agents dial in its certificate
    SANs. After the server's first boot, add the `-agent` Service DNS name (and any
    private/VPN address off-cluster agents use) in **Admin → Settings → Server Certificate**
    and reissue the leaf.

## Stable pool — tagged nodes

```bash
# Label the GPU nodes to run agents on:
kubectl label node gpu-node-1 krakenhashes.io/agent=true

helm install agents deploy/helm/krakenhashes-agent -n krakenhashes \
  --set backend.host=krakenhashes-server-agent.krakenhashes.svc.cluster.local \
  --set enrollment.claimCode='YOUR-CONTINUOUS-VOUCHER' \
  --set gpu.vendor=nvidia
```

Each labeled node runs one agent. Its identity (`agent.key`, certs) persists on a node-local
`hostPath`, so pod restarts and image rolls reuse the same agent — no new rows accumulate.
Remove a node from the pool with `kubectl label node gpu-node-1 krakenhashes.io/agent-`.

## Ephemeral pool — autoscaled burst

```bash
helm upgrade agents deploy/helm/krakenhashes-agent -n krakenhashes --reuse-values \
  --set ephemeral.enabled=true \
  --set ephemeral.autoscaling.enabled=true \
  --set ephemeral.autoscaling.maxReplicas=20 \
  --set ephemeral.autoscaling.prometheus.serverAddress=http://prometheus.monitoring.svc:9090
```

The KEDA `ScaledObject` scales the Deployment on `krakenhashes_agents_desired` and to zero
when it reaches 0. Pair with the Cluster Autoscaler / Karpenter so unschedulable agent pods
bring up GPU nodes and release them when idle.

Ephemeral pods run with `KH_EPHEMERAL=true`: they read config from the environment, never
persist the claim code, and each registers a fresh agent row. Those rows are cleaned up
automatically — see **The stale-agent reaper** below.

!!! info "PostgreSQL trigger fallback"
    If you do not run Prometheus, set `ephemeral.autoscaling.trigger=postgresql` and provide
    a read-only connection-string Secret + a query that returns the desired count. This
    needs no backend metric but is a lower-fidelity signal.

## The stale-agent reaper

Ephemeral agents come and go, so the backend **deletes** ephemeral agents whose heartbeat
has lapsed (by `KH_EPHEMERAL_REAP_AFTER`, default 15m), keeping the agent list clean. Only
agents that enrolled with `KH_EPHEMERAL=true` are eligible — **stable DaemonSet agents are
never reaped**, even though they share the continuous voucher. Cloud agents are unaffected
(they are soft-retired by the cloud reaper). Deletion (not revocation) is used, so the
revocation list does not grow with pod churn.

## GPU vendors

**NVIDIA** (default): `gpu.vendor=nvidia`, image `zerkereod/krakenhashes-agent-nvidia`.

**AMD**:

```bash
--set gpu.vendor=amd \
--set image.repository=zerkereod/krakenhashes-agent-amd
# With the AMD device plugin (preferred):
--set gpu.resourceName=amd.com/gpu --set gpu.amdMountDevices=false
# Without it (direct /dev/kfd + /dev/dri; runs the pod privileged):
--set gpu.amdMountDevices=true
```

Set `gpu.count` for multiple GPUs per pod. Hashcat/John are **not** baked into the images —
they sync from the backend at runtime, so stable pods keep a node-local data `hostPath` to
avoid re-downloading large corpora.

## Off-cluster / VPN agents (hybrid)

In-cluster agents reach the backend on the cluster network (no VPN; isolate with
`networkPolicy.enabled=true`). **Off-cluster** agents must honor the mandatory-VPN design —
run a VPN sidecar and route the agent through its SOCKS5 proxy:

```bash
--set vpn.enabled=true --set vpn.provider=tailscale \
--set vpn.sidecarImage=tailscale/tailscale:latest \
--set vpn.authKeySecret=tailscale-authkey
```

Point `backend.host` at the backend's VPN address, and expose the server `-agent` Service as
a `LoadBalancer` on a private/VPN address.

## Verifying

```bash
kubectl -n krakenhashes get pods -l app.kubernetes.io/instance=agents
# then watch the Agents page in the UI for the new agents to register and connect.
```

A stable agent restarted (delete its pod) should reconnect as the **same** agent — confirm
no new row appears. An ephemeral pod scaled down and left stale should disappear from the
agent list after `KH_EPHEMERAL_REAP_AFTER`.
