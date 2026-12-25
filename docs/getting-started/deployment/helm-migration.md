# Migrating from Docker Compose to Helm

This moves an existing docker-compose KrakenHashes install onto Kubernetes **without
re-enrolling agents or losing stored secrets**. The key is preserving four things; keep them
and existing agents reconnect automatically (the CA is pinned and their mTLS certs stay
valid) and encrypted secrets stay decryptable.

!!! note "Get the charts first"
    The Helm charts live in the repository under
    [`deploy/helm/`](https://github.com/ZerkerEOD/krakenhashes/tree/master/deploy/helm) and are
    **not** on a Helm registry — clone the repo and check out the version you are migrating to,
    then run the `helm` commands below from the repo root (chart path
    `deploy/helm/krakenhashes-server`). See
    [Get the charts](kubernetes.md#get-the-charts) for the full step and the `values.yaml`
    reference.

## What must be preserved

1. **Internal CA + server + client certs** — all six files in `/etc/krakenhashes/certs`
   (`ca.crt`, `ca.key`, `server.crt`, `server.key`, `client.crt`, `client.key`). The
   self-signed provider only adopts an existing identity when **all six** are present;
   otherwise it mints a brand-new CA and every agent must re-enroll.
2. **The active encryption key** — or stored SSO/cloud/VPN secrets become undecryptable.
   The server resolves it in this order: `KH_ENCRYPTION_KEY` (env), the legacy
   `SSO_ENCRYPTION_KEY` (env), then the file `<config>/secrets/encryption.key` (generated on
   first boot). Most compose installs that never set the env var have it in
   `config/secrets/encryption.key` — carry over **whichever one is actually in use**.
3. **`JWT_SECRET`** — so existing sessions/refresh tokens stay valid.
4. **The database** and the **data directory** contents.

## Recommended staged route

### Stage 1 — lift-and-shift with your existing database (lowest risk)

Run the app on Kubernetes while pointing at your **current** Postgres (or a fresh
dump/restore). No database topology change, no agent re-enrollment.

**1. Quiesce and export from the compose host** (config dir is typically `./config`, data
`./data`). Stop the compose app (the `krakenhashes` service) first: it keeps new writes from
being lost during cutover, and it releases the Postgres advisory lock so the Helm backend can
become active (two backends cannot hold it at once).

```bash
docker compose stop krakenhashes   # or: docker compose down  (quiesce before cutover)

ls config/certs    # confirm the six files
# Secrets: JWT_SECRET from .env; for the encryption key use the env value if set,
# otherwise the generated file:
grep -E '^(JWT_SECRET|KH_ENCRYPTION_KEY|SSO_ENCRYPTION_KEY)=' .env
cat config/secrets/encryption.key 2>/dev/null   # the key when no env var was set

# Data directory (wordlists, rules, binaries, hashlists, potfile, branding) — always:
tar czf kh-data.tgz -C ./data .
```

!!! warning "Reusing your current database? Do not dump-and-restore it."
    Stage 1 can point Helm straight at your **existing** Postgres (recommended). In that case
    there is nothing to dump or restore — skip the `pg_dump` here and the restore in step 3.
    Take a dump **only** when migrating to a **separate/fresh** database (now that writes are
    stopped, it is a consistent snapshot):

    ```bash
    pg_dump -Fc -h <db-host> -U krakenhashes krakenhashes > kh.dump   # fresh-DB migration only
    ```

**2. Create the Kubernetes secrets:**

```bash
kubectl create namespace krakenhashes

kubectl -n krakenhashes create secret generic kh-app \
  --from-literal=JWT_SECRET="$OLD_JWT_SECRET" \
  --from-literal=KH_ENCRYPTION_KEY="$OLD_ENCRYPTION_KEY"

kubectl -n krakenhashes create secret generic kh-tls \
  --from-file=ca.crt=config/certs/ca.crt \
  --from-file=ca.key=config/certs/ca.key \
  --from-file=server.crt=config/certs/server.crt \
  --from-file=server.key=config/certs/server.key \
  --from-file=client.crt=config/certs/client.crt \
  --from-file=client.key=config/certs/client.key

kubectl -n krakenhashes create secret generic kh-db \
  --from-literal=DB_PASSWORD="$OLD_DB_PASSWORD"
```

**3. Restore the database — fresh-database migration only**, into a **separate/empty** target:

```bash
pg_restore -h <target-db> -U krakenhashes -d krakenhashes --clean --if-exists kh.dump
```

!!! danger "Never restore over the database you are reusing"
    `--clean --if-exists` DROPS existing objects before restoring. Running it against the
    Postgres you are **reusing** wipes live data. Skip this step entirely when Helm points at
    your current database.

**4. Install the chart, reusing the carried-over material:**

```bash
helm install kh deploy/helm/krakenhashes-server -n krakenhashes \
  --set secrets.existingSecret=kh-app \
  --set tls.existingSecret=kh-tls \
  --set postgresql.mode=external \
  --set postgresql.external.host=<target-db-host> \
  --set postgresql.external.existingSecret=kh-db
```

An init-container seeds the six cert files into the config volume (non-destructively), so the
server adopts the existing CA and **existing agents reconnect without re-enrolling** — their
dial address is already in the carried-over certificate, so keep the backend reachable there.

!!! warning "Reusing an existing database? Add the new k8s address to the SANs manually — keep the old ones"
    The certificate SAN list is stored in the database and is authoritative once the database
    exists. The chart's auto-seed of the agent Service DNS name
    (`config.autoCertDnsNames` / `config.additionalDnsNames`) only applies on the **first boot
    of a fresh database**, so on a **reused** database it does **not** run — the old
    deployment's SAN list carries over unchanged. Existing agents still validate, but new
    **in-cluster** agents that dial the new `<release>-agent.<namespace>.svc.cluster.local`
    name will fail the handshake until you add it. In **Admin → Settings → Server Certificate**,
    **add** that name (and any new VPN/off-cluster address) to the existing list **without
    removing** the addresses the current fleet already dials, then reissue the leaf (the CA is
    never regenerated, so every agent keeps trusting it). Preserve both the old and the new
    addresses so nothing drops during cutover.

**5. Load the data directory** into the data PVC, then restart the backend:

```bash
# Wait for the server pod to exist and come up before copying into it (the pod name
# below does not resolve until the rollout has created a running pod):
kubectl -n krakenhashes rollout status deploy/kh-krakenhashes-server --timeout=600s

POD=$(kubectl -n krakenhashes get pod -l app.kubernetes.io/name=krakenhashes-server -o name)
kubectl -n krakenhashes cp kh-data.tgz "${POD#pod/}:/tmp/kh-data.tgz" -c krakenhashes
kubectl -n krakenhashes exec "$POD" -c krakenhashes -- sh -c 'tar xzf /tmp/kh-data.tgz -C /var/lib/krakenhashes && rm /tmp/kh-data.tgz'

# The backend builds its potfile bloom filter once at startup, so restart it to pick up the
# restored potfile (otherwise duplicate checks miss the restored entries until the next restart):
kubectl -n krakenhashes rollout restart deploy/kh-krakenhashes-server
```

Once the k8s backend is reachable at the address they use, existing agents (systemd/Docker)
reconnect automatically — expect a brief gap during cutover while they move from the stopped
compose instance to the Helm one.

### Stage 2 — move agents at your pace

Keep existing employee/systemd agents as-is. Introduce Kubernetes agent pools incrementally
— see [Agent Kubernetes Deployment](../../agent-guide/kubernetes-deployment.md). Use a
**continuous** voucher so the whole fleet enrolls with one code.

### Stage 3 — adopt HA Postgres (optional)

Later, `pg_dump` from the bring-your-own database and `pg_restore` into a CloudNativePG
cluster, flip `postgresql.mode=cloudnativepg`, and cut over. This is fully decoupled from
Stage 1.

## Rollback

Because Stage 1 does not alter your original database or compose host, rollback is simply
stopping the Helm release and restarting the compose stack. Avoid running both against the
same database at once — the advisory lock prevents two active backends, but point only one
stack at the database to be safe.
