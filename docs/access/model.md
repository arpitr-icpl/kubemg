# The access model

How kubemg decides who someone is and what they may do on a cluster. Read this to understand why a grant resolves the way it does; the day-to-day screens are in [Users and groups](users-and-groups.md).

## System roles

| Role | Meaning |
| --- | --- |
| `superadmin` | Full control, including managing other super admins. The account an IdP outage or an administrative mistake cannot lock you out of. |
| `admin` | Administers kubemg: users, groups, permissions, clusters, settings, guardrails. |
| `user` | An ordinary account. What it reaches on a cluster is entirely a function of its grants. |

Pages and routes that only need "administrator or not" use a coarser `admin`/`user` role derived from the system role, so the two never disagree. A super admin counts as an administrator everywhere. A [machine account](machine-accounts.md) is always `user`.

## Cluster grants

A grant ties a user (directly) or a group (inherited by its members) to a cluster:

| Field | Meaning |
| --- | --- |
| `k8s_role` | `view`, `edit` or `cluster-admin`; for a group on an agent cluster also `custom` (see [Custom role](#the-custom-role)). |
| `namespaces` | Empty means cluster-wide; otherwise the grant is limited to the listed namespaces. |
| `source` | `local` (an administrator wrote it), `sso` (a federation mapping derived it, see [Single sign-on](sso.md)) or `jit` (a time-bound elevation, see [Just-in-time access](jit.md)). |
| `expires_at` | Empty for a standing grant; set for a JIT elevation. |

[Access to an application](applications.md) is separate from these grants. It is used only where none of them covers a call, and it only reads.

A user can hold several grants for one cluster at once. They are kept side by side. Each one counts only where it was given, and none of them widens another.

## Effective access

One resolution answers "what can this person do right now, and where": every live grant, direct or inherited from a group, each with its own namespaces.

1. **An expired grant is dropped on read.** A JIT elevation stops counting the second its window ends, not when a background sweep deletes the row.
2. **Each grant counts only in its own namespaces.** In one namespace, the strongest role among the grants that cover it applies (`cluster-admin` > `edit` > `view` > `custom`). A `custom` grant never lowers another one. A cluster-wide grant covers every namespace. A namespace no grant covers is refused.
3. **A call that names no namespace counts only cluster-wide grants.** That is a list across all namespaces, or a cluster-scoped object such as a node. Somebody with only namespaced grants is refused.
4. **A read-only limit is applied last, to every grant.** [Read-only mode](read-only.md), or a credential issued read-only, lowers each of them to `view` and leaves team groups off the call. No grant lifts it, an administrator's own access included.

Adding someone to a group can never take access away.

| Grants on one cluster | In `team-a` | In `team-b` | Elsewhere, and across all namespaces |
| --- | --- | --- | --- |
| `view` cluster-wide, `edit` on `team-a` | `edit` | `view` | `view` |
| `edit` on `team-a`, `view` on `team-b` | `edit` | `view` | refused |
| `edit` cluster-wide, `view` on `team-a` | `edit` | `edit` | `edit` |

Some places have room for only one role and one list of namespaces, such as `kubemg clusters` and the `k8s_role` and `namespaces` fields of the API. They show a **summary**. With a cluster-wide grant it is the strongest cluster-wide role. Without one it is every namespace held, with the weakest role held in any of them. The summary can say less than somebody holds in one namespace, and never more.

### Worked example

Ada has three grants on `prod-eu`:

| Source | `k8s_role` | `namespaces` | `expires_at` |
| --- | --- | --- | --- |
| Direct (`local`) | `view` | cluster-wide | none |
| Group `platform-devs` (`local`) | `edit` | `team-a,team-b` | none |
| JIT elevation (`jit`) | `cluster-admin` | cluster-wide | in 40 minutes |

While the elevation is live, Ada is `cluster-admin` on the whole cluster. When the window ends, that grant is dropped. She is back to `edit` in `team-a` and `team-b`, and `view` everywhere else. No restore step, no gap.

### Known limits

- **`kubectl auth can-i` answers for the cluster-wide role only.** kubectl asks the question at an address that names no namespace, even with `-n`. Somebody who holds `view` cluster-wide and `edit` in `team-a` is told `no` for a write in `team-a` that would succeed. Somebody with no cluster-wide grant is refused the question itself. The [identity endpoint](rbac-visibility.md#the-identity-endpoint) answers for one namespace.
- **Directory rules are still joined.** Several [group mapping](sso.md#how-mappings-are-evaluated-the-reconcile) rules that give one person access to one cluster are stored as a single grant: the strongest role, over all their namespaces. That grant can be wider than any one of the rules.

## How a grant becomes access on the wire

kubemg holds no per-user credentials on target clusters. Every proxied call is impersonated: the bastion sets `Impersonate-User` to `kubemg:u:<username>` and `Impersonate-Group` to the role's group plus `kubemg:users`. Any credential or impersonation header the client sent is stripped first, so a caller cannot widen what it is impersonated as.

```
Impersonate-User: kubemg:u:ada
Impersonate-Group: kubemg:edit
Impersonate-Group: kubemg:users
```

| Effective `k8s_role` | `Impersonate-Group` |
| --- | --- |
| `view` (also used when the role is empty) | `kubemg:view`, `kubemg:users` |
| `edit` | `kubemg:edit`, `kubemg:users` |
| `cluster-admin` | `kubemg:cluster-admin`, `kubemg:users` |
| `custom` | `kubemg:users`, and the group's team name (see below) |

Groups carry the role, never the namespace list; namespace scope is enforced by the proxy (below).

### The custom role

`custom` is a grant level below `view`. A call under it asserts the person, `kubemg:users` and the team name of the group that holds the grant (`kubemg:g:<kubernetes-name>`), and **none** of `kubemg:view`, `kubemg:edit` or `kubemg:cluster-admin`. RBAC is additive, so a team that should do *less* than `view` (for example open a shell in three named workloads and read nothing else) cannot be built from `view`. With `custom` the team's reach is exactly what the cluster's own Roles bind to `kubemg:g:<kubernetes-name>`, and nothing else.

- It is a **group** grant on an **agent** cluster. It is refused, with the reason, on a direct user grant, on an SSO rule's own Kubernetes role (the rule has no group; grant a local group `custom` and let the rule add people to that group), on a direct-mode cluster, and for a group that has no Kubernetes name yet.
- Until an administrator has confirmed the team on that cluster (see below), a `custom` member asserts only `kubemg:users` and can do nothing beyond what that group is bound to.
- KubeMG's own features treat `custom` as least privilege: Secrets are hidden in GitOps views, a finding cannot be acknowledged, and an alert cannot be muted. Namespace scope, guardrails, JIT and the audit trail work as for any other level.
- `kubemg:users` still reads CRD definitions, Gateway API and Istio objects, and PrometheusRules (`kubemg-custom-resource-view`), so a `custom` member can read those too.
- Removing someone from the group removes the access with no change on the cluster.

A step-by-step example, including the Role to bind and the single sign-on route, is in [Team roles](team-roles.md).

### Team groups

In agent mode, a caller who reaches a cluster through a kubemg group grant is also asserted as that team: `kubemg:g:<kubernetes-name>`, once for each group whose own grant covers the place the call goes to. The *Kubernetes name* is a name each group has besides its display name (see [Team groups](#team-groups) below); `payments` and `platform` below are Kubernetes names. A caller in `payments` and `platform`, both granted `prod` cluster-wide, carries:

```
Impersonate-User: kubemg:u:ada
Impersonate-Group: kubemg:edit
Impersonate-Group: kubemg:users
Impersonate-Group: kubemg:g:payments
Impersonate-Group: kubemg:g:platform
```

So a cluster operator can give a team something the built-in roles cannot, such as exec into three named pods and nothing else, by binding a Role to the team once per cluster:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: payments-debug
  namespace: payments
subjects:
  - apiGroup: rbac.authorization.k8s.io
    kind: Group
    name: kubemg:g:payments
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: payments-debug
```

Who is in the team is then a kubemg membership change; nothing on the cluster changes when someone joins or leaves. RBAC is additive, so a team group adds to the grant's role and never narrows it.

- **Only where the group has a grant.** A group is asserted on the clusters it is granted, never fleet-wide, and there only in the namespaces of its own grant. A group granted `pay` is left off a call to any other namespace, and off a call that names none, whatever else the person holds. A direct user grant or a JIT elevation carries no team group.
- **A name is an identity.** Role bindings in the cluster are by name, so a group deleted and recreated under the same name, then granted and confirmed again, inherits whatever the old team was bound to. Remove the old bindings when a group is deleted.
- **Bind teams with RoleBindings, not ClusterRoleBindings.** A ClusterRoleBinding to a team applies wherever the team is asserted. For a team granted the whole cluster that is every namespace and every cluster-scoped object. A RoleBinding stays in the namespace the team belongs to, even if the team's grant is widened later.
- **Names a group has.** The *display name* is free text, as it always was. The *Kubernetes name* is the only name that reaches a cluster: `kubemg:g:<kubernetes-name>`, the agent's ClusterRole `resourceNames` and the audit rows. It is at most 63 lowercase letters, digits and `-`, starting and ending with a letter or digit, and unique. It defaults to a slug of the display name (`Platform Team` becomes `platform-team`) and can be edited when the group is created. An administrator can set or change it, from the group's card or with `PATCH /api/v1/groups/<id>`, until an administrator has confirmed it on any cluster. From then on it is fixed, even if that confirmation is later withdrawn or cleared, because Role bindings in the clusters may be bound to it and a rename would quietly detach them. Every change is recorded in the audit trail (`group-k8s-name`). A group that existed before this change is given the slug of its display name when the server starts. The server never refuses to start over a name and never chooses between groups: a group whose display name makes no usable slug (`開発`), and every group that shares a slug with another or with a name already in use, is left **without** a Kubernetes name, and the server logs a warning at start naming each. A group without a name is never asserted to a cluster, so it is safe to leave; give it a name from its card when you are ready.
- **Only once the agent allows it.** The agent may impersonate only the groups its ClusterRole names (see below), so a group's *first* grant on a cluster means that cluster's agent package must be re-applied. Until an administrator confirms the re-apply on the cluster's **Agent install** sheet, kubemg leaves the group off the call: sending it would make the API server refuse the whole call, base role included. A held-back group is not silent: the audit record lists it under *Team groups withheld* and the identity in the [access review](rbac-visibility.md) shows it as waiting.
- **Agent mode only.** Direct mode has no agent and binds nothing, so it asserts no team groups.

Deleting a group and creating another with the same name gives the new group every binding on every cluster that named the old one. Delete the bindings with the group, or choose a new name.

### Why the username is prefixed

Without a prefix, an account named `system:serviceaccount:kube-system:backup-operator` would reach the API server as that ServiceAccount and inherit its bindings, whatever its kubemg grant said. Three things close this together:

- **The prefix.** A kubemg account is always `kubemg:u:<username>` to the cluster.
- **The username rule.** A new or renamed account may not contain `:` or a control character. A federated sign-in whose username claim breaks the rule is refused by name, not rewritten. Older accounts are left alone and listed in a warning at startup so you can rename them.
- **The agent's permissions.** The agent may impersonate only the five `kubemg:` groups, plus `kubemg:g:<kubernetes-name>` for each team granted that cluster (named one by one), and no ServiceAccount.

If you bound a RoleBinding to a kubemg username directly (`kind: User, name: ada`), rebind it to `kubemg:u:ada`. Bindings to the `kubemg:` groups, which is how kubemg's own manifests grant access, are unaffected. kubemg's own fixed identities (`kubemg:alarm-watcher`, `kubemg:event-watcher`, `kubemg:shell-runner`) keep their names.

## Where namespace scope is enforced

A grant, a JIT request or an SSO mapping is refused if any namespace it names is not a Kubernetes namespace name (lowercase letters, digits and `-`, at most 63 characters): those names are written into the metrics and log queries kubemg runs for a scoped caller. A grant stored before this check that names something else makes those charts and searches refuse for that caller until an administrator corrects it.

Impersonation cannot express "only these namespaces", so the proxy enforces it: a call naming a namespace that none of the caller's grants covers is refused. Discovery paths are exempt for reading only (kubectl cannot resolve anything without them); without a cluster-wide grant a cluster-scoped call is refused, because there is no namespace to check. The older spellings of an API path that Kubernetes still accepts are read as the call they stand for, so the same checks apply to them. Whatever the grant, the proxy also refuses a path the cluster would read differently from KubeMG - one still carrying a percent-encoded character, a `.` or `..` segment, or an empty segment - because the API server decodes the path once more before it routes. No Kubernetes object name needs any of these. Below `cluster-admin`, a call into the agent's own namespace, or a kubectl read of every Secret at once, is refused as well; see [the agent's namespace](../introduction/security-model.md#the-agents-namespace-is-kubemgs-not-a-tenants). A resource list for a scoped grant is answered by reading each granted namespace and merging the results, never by listing the whole cluster and filtering, so a scoped user cannot learn which other namespaces exist.

## What each role can do

The role's meaning inside an agent-mode cluster comes from ClusterRoles and bindings in the agent's install manifests. The cluster's own RBAC decides every call; kubemg does not keep a second copy of "can `view` write".

| Group | Bound to | Grants |
| --- | --- | --- |
| `kubemg:view` | built-in `view` | Read-only on most namespaced resources. No write verbs. |
| `kubemg:edit` | built-in `edit` | `view` plus create/update/delete on workloads and other namespaced resources. No cluster-scoped objects such as Nodes or ClusterRoles. |
| `kubemg:cluster-admin` | built-in `cluster-admin` | Full control cluster-wide, including RBAC. |
| `kubemg:readonly` | `kubemg-readonly` | Reading nodes, node metrics, persistent volumes and storage classes. Added to `kubemg:view` only for a `cluster-admin` whose call is [read-only](read-only.md), once the agent package is [confirmed](../clusters/agent.md#the-read-only-group). |
| `kubemg:users` | CRD discovery, `kubemg-custom-resource-view`/`-edit`, `system:discovery` | Baseline on every call: list which CRDs exist, read (and, at `edit` or above, write) Gateway API and five Istio groups, and API discovery. |

Browsing a custom resource from an operator outside those groups is a generic list and YAML editor with no RBAC to read or write it, unless an administrator adds that API group to `kubemg-custom-resource-view`/`-edit` and re-applies the manifests.

## The direct-mode gap

In direct mode kubemg mints a token but binds no RBAC to it, so the permission matrix governs only kubemg's own authorization, not the cluster's. Agent mode closes the gap. Details in [Connection modes](../clusters/connection-modes.md). This is why [machine accounts](machine-accounts.md) refuse direct mode.

## Disabled accounts

Disabling an account takes effect immediately, not when its session token expires. Every request re-reads the account and a disabled one gets `403 this account is disabled`. A machine token stops at its next call too. Demoting an administrator works the same way: an admin route reads the role from the account, not from the session token, so a demoted administrator's existing session loses the admin routes at its next request.

## Self-protection rules

- A caller can never delete, disable or change the system role of **its own** account. This is what guarantees an active admin always remains, even for the only admin left.
- Only a super admin may create or manage another super admin.

## FAQ

**What happens to an open shell, followed log or port-forward when a grant changes?**

- **Agent mode:** the change applies to anything opened after it, at the very next call. A socket already open is not interrupted. The one exception is a log followed through [application access](applications.md), which ends within 30 seconds.
- **Direct mode:** the kubeconfig's token is valid on the cluster until it expires, whatever happens to the grant in kubemg.

??? info "Why a scoped user is not answered by filtering a cluster-wide list"
    Listing everything and discarding rows outside the grant would still leak the names of the other namespaces. Reading the granted namespaces one at a time never issues a cluster-wide list.
