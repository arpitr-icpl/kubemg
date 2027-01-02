# Choosing a deployment

kubemg's management plane (console and gateway in one binary) ships as one
image, `ghcr.io/kubemg/kubemg`. Pick Docker Compose or Helm below; the dev stack
is for evaluation only.

| | Dev stack (`make up`) | [Docker Compose](docker-compose.md) | [Kubernetes (Helm)](kubernetes.md) |
|---|---|---|---|
| Builds from source | Yes | No, pulls published images | No, pulls published images |
| Runs on | Your laptop | A single VM or bare host | A cluster |
| TLS | Self-signed, on by default | Self-signed, or your cert in `ssl/` | At the pod or at an ingress, see [TLS](tls.md) |
| CORS | Needed (Vite on another port) | Not needed | Not needed |
| Use it for | Evaluating or developing kubemg | A real install with no Kubernetes to host it | A real install alongside the clusters it manages |

No Kubernetes to host it, or want the fewest moving parts: use
[Docker Compose](docker-compose.md). Already running Kubernetes: use the
[Helm chart](kubernetes.md).

The clusters kubemg manages need not be where it runs. A target cluster only
ever dials **out** to the management plane's public address.

## What the management plane needs, regardless of where it runs

- **PostgreSQL 16.** Users, grants, clusters, settings and the audit trail
  live there. See [Database](database.md).
- **A public URL every target cluster can dial.** `KUBEMG_PUBLIC_URL` (or the
  Settings override) goes into every agent install command and kubeconfig. It
  must be the address a remote cluster reaches, not a listen address or
  `localhost`.
- **TLS in front of it.** Not optional: `kubectl` will not send a bearer token
  over plain `http://`, so `kubectl exec` and every generated kubeconfig fail
  without it. See [TLS and certificates](tls.md).
- **A persistent volume for session recordings**
  (`KUBEMG_SESSION_RECORDING_DIR`, default `/var/lib/kubemg/recordings`).
  Unmounted, recordings vanish on restart, and they are the evidence an
  auditor asks for.
- **The database, backed up.** Unless you supply a certificate, kubemg mints
  one on first boot, pins it into every agent package, and keeps it in the
  database as well as on disk. Losing the database loses it, plus every
  agent's registration token. See
  [TLS](tls.md#the-minted-certificate-is-kept-in-the-database-too).

## Sizing and high availability

**One kubemg replica is the default, and enough for most installs.** An agent
holds one connection, to the replica it reached. Two replicas that do not know of
each other each serve only their own agents, and answer `503 no agent tunnel is
attached to this cluster` for the rest, so never simply raise the count.

With one replica, availability comes from restarting quickly. After a restart
every agent reconnects on its own, usually within seconds. One that kept failing
while kubemg was down waits up to 90 seconds between attempts. On Kubernetes use
`strategy: Recreate`, see [Kubernetes](kubernetes.md#replicas).

**Several replicas** can find each other instead. Each records the agents it
holds in the database, and passes a call for any other cluster on to the replica
that holds it. An upgrade then moves the agents over before the old replica
stops, and a lost node costs its own agents the time they take to reconnect.
Agents need no change. It is off by default; on Kubernetes the chart sets it up,
see [Several replicas](kubernetes.md#several-replicas).

The database stays a single point: with it down, no replica can authorise a call.

The recordings directory is the only local state; put it on a persistent
volume. The pinned certificate is not local state: every boot writes it back
from the database.

## Next

- [Docker Compose](docker-compose.md) for the single-host path
- [Kubernetes](kubernetes.md) for the Helm chart
- [TLS and certificates](tls.md)
- [Environment reference](environment.md)
- [Production checklist](production-checklist.md)
