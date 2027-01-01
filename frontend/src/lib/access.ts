import type { AccessScope, Cluster } from '../api/types'
import type { ResourceKey } from './resources'

/*
 * What the person's own grants let the console offer, and where.
 *
 * Each grant counts only in the namespaces it was given for, so a cluster has
 * no single role to ask about: every question here names a place. The server
 * decides each call either way. This only spares a button it would refuse.
 */

/** Anything that carries a grant: a cluster in the fleet list, a row of a review. */
export type Granted = Pick<Cluster, 'k8s_role' | 'namespaces' | 'scopes'>

const ROLE_RANK: Readonly<Record<string, number>> = { custom: 1, view: 2, edit: 3, 'cluster-admin': 4 }

const rank = (role: string) => ROLE_RANK[role] ?? 0

/**
 * The live scopes, widest first. An answer without `scopes` is one grant, the
 * role and namespaces beside it. One whose scopes have all run out is none:
 * falling back there would give back what just ended.
 */
export function accessScopes(access: Granted, now = Date.now()): AccessScope[] {
  if (!access.scopes?.length) {
    return access.k8s_role
      ? [{ role: access.k8s_role, namespaces: access.namespaces ?? [], source: '' }]
      : []
  }
  return access.scopes
    .map((scope) => ({ ...scope, namespaces: scope.namespaces ?? [] }))
    .filter((scope) => !scope.expires_at || new Date(scope.expires_at).getTime() > now)
    .sort(
      (a, b) =>
        Number(a.namespaces.length > 0) - Number(b.namespaces.length > 0) ||
        rank(b.role) - rank(a.role) ||
        a.namespaces.join().localeCompare(b.namespaces.join()),
    )
}

/**
 * The strongest role that holds in one namespace. Without a namespace the
 * question is about the whole cluster, which only a cluster-wide grant answers.
 */
export function roleAt(access: Granted, namespace?: string): string | null {
  let best: string | null = null
  for (const scope of scopesAt(access, namespace)) {
    if (best === null || rank(scope.role) > rank(best)) best = scope.role
  }
  return best
}

/** The scopes that count in one namespace, or, without one, on the cluster. */
function scopesAt(access: Granted, namespace?: string): AccessScope[] {
  return accessScopes(access).filter(
    (scope) =>
      scope.namespaces.length === 0 || (!!namespace && scope.namespaces.includes(namespace)),
  )
}

/**
 * Whether the role itself is `edit` or more in a namespace. It is for the few
 * writes KubeMG decides by itself, where a team group changes nothing.
 */
export function holdsEdit(access: Granted, namespace?: string): boolean {
  const role = roleAt(access, namespace)
  return role === 'cluster-admin' || role === 'edit'
}

/**
 * The API groups where `edit` may change every kind, cluster-scoped ones such as
 * GatewayClass included. It is what the ClusterRole `kubemg-custom-resource-edit`
 * gives `kubemg:edit` in backend/pkg/agentpkg/base/rbac.yaml: change both together.
 * That role's one other rule, on PrometheusRules, is for a namespaced kind.
 */
const EDIT_COVERS_GROUPS: ReadonlySet<string> = new Set([
  'gateway.networking.k8s.io',
  'networking.istio.io',
  'security.istio.io',
  'telemetry.istio.io',
  'extensions.istio.io',
  'install.istio.io',
])

/** Whether a resource key, `crd:group/version/plural`, is served in one of them. */
function editCoversGroup(kind?: ResourceKey): boolean {
  return !!kind?.startsWith('crd:') && EDIT_COVERS_GROUPS.has(kind.slice(4).split('/')[0])
}

/**
 * Whether to offer a change to something in this namespace, or, without one, to
 * something that belongs to the cluster. Outside a namespace `edit` changes only
 * the kinds above, and only when it is held on the whole cluster, so a caller
 * that may be asking about a cluster-scoped object passes its `kind`.
 *
 * A team group that is asserted there may be bound to more than the role, and
 * only the cluster knows, so it is left to answer. Read-only mode asserts none.
 */
export function mayWrite(access: Granted, namespace?: string, kind?: ResourceKey): boolean {
  const role = roleAt(access, namespace)
  if (role === 'cluster-admin') return true
  if (role === 'edit' && (namespace || editCoversGroup(kind))) return true
  return scopesAt(access, namespace).some((scope) => (scope.team_groups ?? []).length > 0)
}

/** Where one scope holds. */
export function scopePlace(scope: Pick<AccessScope, 'namespaces'>): string {
  return scope.namespaces.length > 0 ? scope.namespaces.join(', ') : 'all namespaces'
}

/** Each distinct role and where it holds, one line per scope. */
export function accessLines(access: Granted): string[] {
  const lines = accessScopes(access).map((scope) => `${scope.role} · ${scopePlace(scope)}`)
  return [...new Set(lines)]
}
