# Tunnel and proxy

`backend/pkg/bastion` is the part of kubemg that makes the whole security model
possible: the cluster dials it, it never dials the cluster, and every Kubernetes
call - console read, `kubectl`, exec, port-forward - leaves through the same
door.

| File | What it owns |
|---|---|
| `server.go` | The tunnel endpoint the agent connects to |
| `registry.go` | Which clusters currently have a live tunnel |
| `proxy.go` | Resolving a request to a tunnel, authorising it, forwarding it |
| `applications.go` | Calls let through by access to an application |
| `appowner.go` | Which application owns an object |
| `appshape.go` | The fields such a caller is shown |
| `stream.go` | Multiplexing long-lived streams over one connection |
| `exec.go` | Exec and attach, and the recording tee |
| `shell.go` | The browser shell's session |
| `audit.go` | The record every call produces |
| `protocol.go` | The wire format, mirrored in the agent module |
| `token.go` | Registration tokens |

## The handshake

`GET /agent/v1/tunnel` sits **outside** the JWT middleware - the agent
authenticates with its registration token, which is the only credential kubemg
holds for an agent-mode cluster. The install package routes
(`GET /install/:ticket/agent.yaml` and `.../kustomize.tar.gz`) are
unauthenticated too, but the path carries a **single-use download ticket**,
never the registration token (`pkg/api/agent_install.go`). The ticket is the
`ws_tickets` pattern: 256 bits, `kmgi_`-prefixed, only its SHA-256 stored in
`agent_install_tickets`, redeemed by one `DELETE … RETURNING` so any replica
can serve it and exactly one fetch wins. It is minted on every JSON read of
`GET /api/v1/clusters/:id/kustomize`, lives `installTicketTTL` (15 min), and
both URLs share it - whichever form is fetched first spends it. A path segment
with the tunnel token's `kmg_` prefix is refused `410` **by shape, without a
lookup**, so a pre-ticket URL is dead whether or not its token is live. A store
error on redeem refuses.

**Rotation** (`POST /api/v1/clusters/:id/agent-token/rotate`, admin): the new
token is written and the cluster's outstanding tickets deleted in one
transaction (`db.RotateClusterAgentToken`) - a ticket renders the *current*
token at fetch time, so a leaked pre-rotation URL would otherwise hand out the
new one. Then `Server.Retire` closes the local tunnel with a close frame naming
the reason (`ErrCredentialRetired`); a tunnel held by another replica is closed
by `RunCredentialSweep` (30s), which re-resolves every live tunnel's token.
**The sweep fails open on a store error** - a database blip must not drop the
fleet, and the handshake still refuses the old token. No grace window. The
agent reads its Secret as env vars, fixed at container start, so the pod
template carries `kubemg.io/secret-checksum` (`agentpkg.secretChecksum`, a
truncated SHA-256 of URL+token+CA): without it a re-apply after rotation
updated the Secret and left the pod presenting the old token forever - found
by the e2e pass, not by a test.

**Displacement** (`Registry.Add` is newest-wins) writes `agent-displaced` via
`Server.UseAuditor`: user `kubemg:agent`, source address on the context, and
both agents' versions, both connection times and the previous address in the
path's query (the audit row has no free-text column, and the path is what the
table, the SIEM forward and an alarm all carry). A rolling Deployment
displaces too, and is recorded identically - nothing can tell the two apart
that an impostor cannot imitate. Both agent verbs are on `auditpolicy`'s
unsuppressible floor and in the alarm verb vocabulary.

**Connects and disconnects** (`recordConnect`, `recordDisconnect`) write
`agent-connected` and `agent-disconnected`, also on the unsuppressible floor. A
displaced tunnel writes no disconnect: `Registry.Remove` answers false for it, and
`agent-displaced` already says what became of it. A drop carries status 500 and
its cause, but `alarmAuditor` does not count it as denied, so a "refusals only"
rule does not page for a network blip.

`ProtocolVersion` is checked at the handshake and a mismatch is refused. Bumping
it is a breaking change that requires every agent to be upgraded, so it is a
decision rather than a bump. What can be added without one is negotiated as a
**capability** instead (`negotiateCapabilities`, `welcome.capabilities`) - see
the agent page for `response-parts`, `binary-stream-data` and the two outbound
queues. The tunnel
files `response_part` frames on the waiting call itself (`pendingCall`), so a
caller that gives up takes its parts with it (`forget`) - a body part-sent and
never finished is not held for the life of the tunnel. A body past
`maxResponseBody` becomes an agent error rather than a truncated answer, and
parts across **all** pending calls share one `assemblyBudget` (128 MB: the
agent's 16 concurrent calls at its 8 MB cap), so an agent holding a leaked
token cannot part-fill every request in flight; the part that would cross it
fails its own call, never the tunnel. `maxResponseBody` is 16 MB unless the
operator sets `KUBEMG_TUNNEL_MAX_RESPONSE_BYTES` (16 to 64 MiB), and the budget
stays 128 MB whatever it is: a raised ceiling lets one response grow, never the
memory one tunnel may hold. A ceiling that was set is announced in
`welcome.max_response_bytes`, and the agent sends no more than the lower of it
and its own `KUBEMG_MAX_RESPONSE_BYTES`; an agent or server that predates the
field keeps 8 MB.

**The console's reads cross the tunnel compressed.** `Proxy.Call` sends
`Accept-Encoding: gzip`, so the agent's HTTP client passes the API server's
compressed answer through instead of undoing it - a wide pod list is a tenth of
the bytes on the one WebSocket every user shares. `decodeBody` undoes it before
any caller sees the response, under `maxDecodedBody` (8 MB). That is the ceiling
the agent's cap used to enforce on these same bytes when its client decompressed
them, so a read refused before is refused now; it is also the guard against a
few kilobytes of gzip from an agent holding a leaked token expanding into the
server's memory. Past it, or on a stream that is not valid gzip, the call fails
502 and the audit row carries why. Streams (`Watch`, exec, logs) and the kubectl
passthrough are untouched: the passthrough hands the client whatever encoding it
asked for.

## Proxying a request

`ANY /api/v1/clusters/:id/proxy/*path` is the entire `kubectl` server surface.
Every verb lands there. `Proxy.resolve` runs the checks in a fixed order, and the
**first** of them is the revocation snapshot.

Three things the proxy does itself, and one it deliberately does not:

- **Namespace scope** is enforced here. A path none of the caller's grants
  covers is refused before it reaches the cluster.
- **Guardrails** are the one refusal kubemg makes on its own initiative.
- **Impersonation headers** are set from the caller's identity, so the cluster's
  RBAC answers for the person.
- **Role is not enforced locally.** What a role may do is the cluster's own RBAC
  to decide, and duplicating that here would create two answers that can
  disagree.

### The grant is narrowed first

`resolve` loads the caller's access on the whole cluster. `grantForCall` then
narrows it to the place this call goes, with `UserClusterAccess.At` ([the
store](backend.md#the-store)). **Every entry point does this before anything
reads the grant**: `Handle`, `CallWithHeader` (which `Call` wraps) and `Watch`.
The impersonation headers, the audit row and each refusal are then about one
identity. A new entry point that reads the grant before narrowing it sends the
summary role, and may leave out a team group that belongs on the call.

Where no scope covers the call, `grantForCall` returns the summary without team
groups, beside the reason for the refusal. Discovery is the one such call that
is let through.

### One function refuses

`Proxy.vet` makes every refusal kubemg has for a console call, in this order:
the path and the namespaces, read-only mode, the agent's namespace, the
guardrails. `CallWithHeader` and `Watch` both call it, and record and answer what
it returns. `Handle` keeps its own sequence because it has more to refuse, such
as a read of every Secret in the cluster, whose answer would go to the caller as
it is. Calls under application access are refused in a third place
([below](#access-to-an-application)). **A new refusal goes in `vet`, in `Handle`,
and, if it can apply to a read, in the application path.**

`Proxy.Refusal` asks `vet` without making the call. It sends nothing, records
nothing and uses none of the caller's rate. A run of several writes asks it about
every call before the first one; Helm's `mayCall` in
`pkg/api/resources_helm_apply.go` is the example.

### Access to an application

Somebody with access to one application has no grant on the cluster. RBAC cannot
select by owner, so the decision is kubemg's alone, and the third place where
refusals are made. The rules a reader sees are in [Access to an
application](../access/applications.md).

`resolve` no longer refuses a caller with no grant; it reports `held`. `Handle`
then calls `handleApplication` before `grantForCall`. It answers only when no
grant covers the call. A caller who holds a grant and asks for a namespace none of
their applications is in keeps the ordinary refusal. The console's routes in
`pkg/api/my_applications.go` skip `Handle` and enter through `ApplicationPods`,
`ApplicationWorkloads`, `ApplicationHealth` and `ApplicationLog`, which end in the
same functions. **So a refusal that applies to a read goes in `handleApplication`,
`consoleRead` and `ApplicationLog`**; today those are the agent's namespace and the
guardrails.

Rules, each with its reason:

- **Application access is never added to `AccessForUser`.** Every route asks that
  for a grant, so every route is closed to these callers until it asks for
  application access by name.
  `TestNoOtherRouteAnswersSomebodyWithOnlyApplicationAccess` walks the route table.
- **One function decides who owns what**: `targetOwns`. The proxy, the candidates
  list and the check on a saved target all use it, so what is offered can be saved,
  and what is saved gives access. A release beside the object beats an object target.
- **The owner chain is followed by `uid`, and labels are never read.** Anybody who can
  make a pod can write any label or owner name on it. A failed read, a loop or more
  than eight steps is "not owned".
- **A failed owner read fails the whole list** (`ownerWalk.failed`). A short list would
  look like a full one.
- **Nothing is asked of the cluster because of a name or a selector until ownership is
  settled.** `located` and `ownedIDs` list the kind first. Otherwise the number of calls
  would tell another application's pod from a name that does not exist. Both get
  `notYours`, word for word.
- **An answer is built from the fields in `appshape.go`**, never the cluster's object
  with parts removed. A new Kubernetes field stays hidden until somebody names it.
  Messages written for people are left out: they quote commands and probe answers.
- **The cluster is read in pages of kubemg's own size, never the caller's `limit`**, and
  the continue token is sealed. A page of one would count what is not theirs, and the
  cluster's token holds the name of the last object read.
- **The agent's and the cluster's words never reach the person or their record.** They
  hold names and addresses. `clusterRefusal`, `agentRefusal` and `tunnelRefusal` give
  fixed sentences and log the rest. `CallError.byCluster` keeps `refused_by` off a
  refusal that was the cluster's.
- **A followed log is asked about again** every ten seconds (`stillAllowed`): the
  credential, the account and the access. Other streams are decided once, when they open.

Owners are read as `kubemg:application-reader` in the `cluster-admin` group, as
metadata only, because the caller may not be able to read them. Answers, and what the
cluster said is not there, are cached for five seconds, keyed by the `uid` the cluster
gave. A failure is never cached. The call itself goes as the person with `kubemg:view`
and no team groups (`clusterGrant`).

When nobody's access is left, `no access to this cluster` is a `Status`, except on
discovery paths. There it is `text/plain`, because kubectl prints `unknown` for a
`Status` it gets during discovery.

### Reading the path

`ParsePath` is the only reader of an API path, and every check trusts its answer.
It also reads the older spellings, with `watch`, `proxy` or `redirect` in front
of the address. It takes the word off as the API server does, puts it in
`APIPath.Legacy`, and fills the other fields as for today's form (`redirect` in
the core group only). `currentSpelling` rewrites such a path so that
`guardAPIRequest` can match a guardrail against both forms; the stricter answer
holds. Do not split a path by hand in a check.

`Proxy.Call` sends `application/merge-patch+json` on a PATCH. `application/json`
is a 415, and because the patchers are best-effort it failed silently - which is
exactly the kind of bug the content-type helper exists to prevent.

Every record carries the **object's name** (`Event.Name`, `audit_events.name`),
decided by `ObjectName`. Every verb but `create` names its object in the path, so
`ParsePath` answers. A create posts to the collection, so its name is read off the
**API server's answer** (`metadata.name`, generateName already resolved) - never
off the request body, because what was asked for is not what was made. In `Call`
it is read after `decodeBody`, so it costs no second decode; in the kubectl
passthrough the whole body is already in hand, but a name is taken only from a
plain-JSON answer - a gzip or protobuf answer is forwarded as it came and the row
goes unnamed rather than the proxy decoding it for the trail. A refused create
(any non-2xx) is never named, and a value that is not a plausible object name
(control characters, past 253 bytes) is dropped: the tunnel is a trust boundary.
Streams take the name from the path only. `SlogAuditor` and the forwarder emit it
as `name`.

A refusal from the proxy is a Kubernetes `Status` (`refusalBody`), because
client-go prints nothing else: any other JSON reaches the terminal as
`an error on the server ("unknown")`. The same text is repeated as `error`, which
is the field the console reads.

## Revocation

An agent-mode kubeconfig carries a proxy-scoped JWT with a `jti`. Revoking it
means adding that `jti` to a **published immutable snapshot** (`pkg/credentials`)
that the proxy reads lock-free as its first check, answering 401.

The snapshot is republished *before* the revoke call answers, and a refresher
picks the change up on sibling replicas within thirty seconds. **An unreadable
register fails open on nothing**: a failed refresh keeps the previous snapshot,
never empties it and never inverts it. Only live agent-mode revocations are in
it, because direct mode cannot be revoked this way at all - a direct-mode
kubeconfig is backed by a service account in the cluster, so revoking is
all-or-nothing per cluster and is reported as such rather than silently
half-done.

**Never report a revoke that did not happen.** A revoke that could not land
carries its reason as the audit record's error.

## Streaming

Protocol v2 multiplexes streams over the one tunnel connection by correlation ID.
Two shapes:

- `serveBodyStream` for a watch or `logs -f` - a response body that never ends.
- `serveUpgradeStream` for exec, attach, port-forward and the browser shell -
  verbatim bytes in both directions.

A backlogged stream is killed **alone**. It must never block the tunnel, because
one slow `logs -f` would otherwise take every other cluster call with it.

One client message leaves the agent as **one** WebSocket frame, and the two ends
hold each other to it through `MaxSessionMessage` (1 MiB, mirrored in both
protocol copies). The API server's exec endpoint reads each *frame* as a
message, so a message the agent's writer fragments arrives as a short stdin
write followed by frames whose first data byte is read as a channel number -
silent truncation. The agent's dialer therefore writes with a buffer that size
(pooled, so it is held only during a write), and `serveUpgradeStream` sets it
as the client socket's read limit, refusing anything larger with `1009` rather
than forwarding it. The limit also keeps one message from becoming a tunnel
frame past the agent's `maxFrame` read limit, which would drop the tunnel for
every session on the cluster.

kubectl tries `exec` and `attach` over WebSocket, tries again over SPDY on any
refusal, and prints only that second answer. So `refuseSPDYSession` asks the
cluster the same call without an upgrade, which can open no session, and answers
with whatever it was refused for. A caller the cluster would have let in gets a
501 naming the environment variable.

`port-forward` rides the upgrade path over WebSocket. SPDY is refused with a 501
that names `KUBECTL_PORT_FORWARD_WEBSOCKETS=true`, so the error tells the
operator the fix rather than just failing.

A browser terminal authenticates with `?access_token=<ticket>`, accepted **only
on a `GET` upgrade to a route named in `wsTicketRoutes`** (`auth.Manager.AcceptWSTicketsOn`;
`TestWSTicketRoutesAreRegistered` keeps the list in step with the router), and the query is stripped before the request reaches
the cluster or the audit trail. The value is never the session JWT: the console
mints a ticket with `POST /auth/ws-ticket` just before opening the socket -
32 random bytes, single-use, twenty seconds (`pkg/auth/wsticket.go`). Tickets
live in the `ws_tickets` table, keyed on their SHA-256, and are redeemed with one
`DELETE … RETURNING`: the mint and the upgrade are two requests a load balancer
owes no affinity, so a ticket held in process memory was refused by every
replica but the one that minted it. A store that cannot be read refuses the
upgrade.

## Recording

Every exec and attach is teed into an asciinema v2 cast, gzipped, encrypted with
AES-256-GCM in chunks, written `0600` inside a `0700` directory. Never a second
session - the recording rides the stream that already exists.

- The correlation key is the session ID minted at stream open, not an audit row
  id.
- A recorder that fails to start logs an error and turns recording off. It never
  blocks a console from opening.
- A truncated, reordered or altered file **fails to decrypt** rather than
  replaying short.
- Whether a file is encrypted is read from the file's own magic bytes, not from
  the current configuration - otherwise rotating the setting would misread old
  files.
- Watching a recording is itself audited. Reading the index deliberately is not.

`port-forward` is not recorded: there is no terminal to record, only bytes.

## The browser shell

A `kubectl` pod kubemg runs, one per user per cluster, and the interesting part
is what it does **not** hold: the pod has no cluster credential at all,
`automountServiceAccountToken: false` on a service account granted nothing.
Reach arrives as a proxy-scoped kubeconfig for the caller, written over an exec
on **stdin** - never a Secret, never an environment variable, never in the audit
path or a recording.

It is ephemeral twice: an idle sweep behind a lease, and the pod's own
`activeDeadlineSeconds`, which still expires the pod while kubemg is down. The
idle clock is an annotation on the pod rather than a database row, so it cannot
disagree with the thing it describes.

`helm` was in that image and was deliberately removed - its release binaries
carried a Go standard library behind Go's own security releases. The console
installs, upgrades, rolls back and uninstalls through the tunnel instead.

`kubectl` could not leave the same way, and it ran into the same problem in
0.14.0: v1.37.1 on dl.k8s.io was built on Go 1.26.8 with `golang.org/x/net`
v0.57.0, and the release scan refused it. So `shell/Dockerfile` compiles it
instead, from the release's own `kubernetes-src.tar.gz`, checked against the
sha256 the release publishes. Only the Go toolchain (`GO_IMAGE`) and x/net
(`XNET_VERSION`) change. The build cross-compiles on the builder's platform
(no cgo), so both architectures take about half a minute. Go back to the
downloaded binary once a Kubernetes patch release is built on a toolchain the
scan accepts; `go version -m kubectl` says which one a release used.
