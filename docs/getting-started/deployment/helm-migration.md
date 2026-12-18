# Migrating from Docker Compose to Helm

This moves an existing docker-compose KrakenHashes install onto Kubernetes **without
re-enrolling agents or losing stored secrets**. The key is preserving four things; keep them
and existing agents reconnect automatically (the CA is pinned and their mTLS certs stay
valid) and encrypted secrets stay decryptable.

## What must be preserved

1. **Internal CA + server + client certs** — all six files in `/etc/krakenhashes/certs`
   (`ca.crt`, `ca.key`, `server.crt`, `server.key`, `client.crt`, `client.key`). The
   self-signed provider only adopts an existing identity when **all six** are present;
   otherwise it mints a brand-new CA and every agent must re-enroll.
2. **`KH_ENCRYPTION_KEY`** — or stored SSO/cloud/VPN secrets become undecryptable.
3. **`JWT_SECRET`** — so existing sessions/refresh tokens stay valid.
4. **The database** and the **data directory** contents.

## Recommended staged route

### Stage 1 — lift-and-shift with your existing database (lowest risk)

Run the app on Kubernetes while pointing at your **current** Postgres (or a fresh
dump/restore). No database topology change, no agent re-enrollment.

**1. Export from the compose host** (config dir is typically `./config`, data `./data`):

```bash
pg_dump -Fc -h <db-host> -U krakenhashes krakenhashes > kh.dump
ls config/certs    # confirm the six files
tar czf kh-data.tgz -C ./data .
# Note the JWT_SECRET and KH_ENCRYPTION_KEY values from your .env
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

**3. Restore the database** into your target Postgres (existing/managed, or a fresh DB):

```bash
pg_restore -h <target-db> -U krakenhashes -d krakenhashes --clean --if-exists kh.dump
```

**4. Install the chart, reusing the carried-over material:**

```bash
helm install kh deploy/helm/krakenhashes-server -n krakenhashes \
  --set secrets.existingSecret=kh-app \
  --set tls.existingSecret=kh-tls \
  --set postgresql.mode=external \
  --set postgresql.external.host=<target-db-host> \
  --set postgresql.external.existingSecret=kh-db
```

An init-container seeds the six cert files into the config volume (non-destructively), so
the server adopts the existing CA. Add the new Service DNS name to the certificate SANs
(Admin → Settings → Server Certificate) so agents dialing it pass the TLS handshake — see
[Kubernetes Deployment](kubernetes.md#ui-ingress-cert-manager).

**5. Load the data directory** into the data PVC:

```bash
POD=$(kubectl -n krakenhashes get pod -l app.kubernetes.io/name=krakenhashes-server -o name)
kubectl -n krakenhashes cp kh-data.tgz "${POD#pod/}:/tmp/kh-data.tgz" -c krakenhashes
kubectl -n krakenhashes exec "$POD" -c krakenhashes -- sh -c 'tar xzf /tmp/kh-data.tgz -C /var/lib/krakenhashes && rm /tmp/kh-data.tgz'
```

Existing agents (systemd/Docker) keep connecting throughout.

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
