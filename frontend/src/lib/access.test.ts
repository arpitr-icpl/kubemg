import { describe, expect, it } from 'vitest'

import type { AccessScope } from '../api/types'
import { accessLines, accessScopes, holdsEdit, mayWrite, roleAt } from './access'
import type { Granted } from './access'

/*
 * Each grant counts only where it was given. These follow the cases in the
 * design: what is asked is always "here", and a wider or stronger grant
 * somewhere else never answers for it.
 */

const scope = (role: string, ...namespaces: string[]): AccessScope => ({
  role,
  namespaces,
  source: 'local',
  expires_at: null,
})
const held = (...scopes: AccessScope[]): Granted => ({ k8s_role: 'view', namespaces: [], scopes })

describe('roleAt', () => {
  it('raises a cluster-wide view only in the namespace that has more', () => {
    const access = held(scope('view'), scope('edit', 'a'))
    expect(roleAt(access, 'a')).toBe('edit')
    expect(roleAt(access, 'b')).toBe('view')
    expect(roleAt(access)).toBe('view')
  })

  it('keeps two namespaces apart and holds nothing in a third', () => {
    const access = held(scope('edit', 'a'), scope('view', 'b'))
    expect(roleAt(access, 'a')).toBe('edit')
    expect(roleAt(access, 'b')).toBe('view')
    expect(roleAt(access, 'c')).toBeNull()
    expect(roleAt(access)).toBeNull()
  })

  it('does not let a narrow view lower a cluster-wide edit', () => {
    const access = held(scope('view', 'a'), scope('edit'))
    expect(roleAt(access, 'a')).toBe('edit')
    expect(roleAt(access)).toBe('edit')
  })

  it('answers the same in any order', () => {
    const scopes = [scope('view'), scope('edit', 'a'), scope('cluster-admin', 'b')]
    const turned = [scopes[2], scopes[0], scopes[1]]
    for (const at of ['a', 'b', 'c', undefined]) {
      expect(roleAt(held(...turned), at)).toBe(roleAt(held(...scopes), at))
    }
    expect(accessLines(held(...turned))).toEqual(accessLines(held(...scopes)))
  })

  it('stops counting an elevation at its expiry', () => {
    const elevation = (at: number) => ({
      ...scope('edit', 'a'),
      source: 'jit',
      expires_at: new Date(at).toISOString(),
    })
    expect(roleAt(held(scope('view'), elevation(Date.now() + 60_000)), 'a')).toBe('edit')
    expect(roleAt(held(scope('view'), elevation(Date.now() - 1)), 'a')).toBe('view')
    // Nothing left is no access, never the summary beside it.
    expect(roleAt(held(elevation(Date.now() - 1)), 'a')).toBeNull()
  })
})

describe('an answer without scopes', () => {
  it('is the one role it always was', () => {
    const old: Granted = { k8s_role: 'edit', namespaces: ['a'] }
    expect(roleAt(old, 'a')).toBe('edit')
    expect(roleAt(old, 'b')).toBeNull()
    expect(accessLines(old)).toEqual(['edit · a'])
    expect(accessScopes({ k8s_role: '', namespaces: [] })).toEqual([])
  })
})

describe('mayWrite', () => {
  it('takes edit in the namespace, and cluster-admin outside one', () => {
    const access = held(scope('edit'))
    expect(mayWrite(access, 'a')).toBe(true)
    expect(mayWrite(access)).toBe(false)
    expect(mayWrite(held(scope('cluster-admin')))).toBe(true)
    expect(mayWrite(held(scope('cluster-admin', 'a')))).toBe(false)
    expect(mayWrite(held(scope('view')), 'a')).toBe(false)
  })
})

describe('a cluster-scoped kind that edit covers', () => {
  const gatewayClass = 'crd:gateway.networking.k8s.io/v1/gatewayclasses'

  it('takes edit on the whole cluster', () => {
    expect(mayWrite(held(scope('edit')), undefined, gatewayClass)).toBe(true)
  })

  it('never takes edit in a namespace, or view', () => {
    expect(mayWrite(held(scope('edit', 'a')), undefined, gatewayClass)).toBe(false)
    expect(mayWrite(held(scope('view'), scope('edit', 'a')), undefined, gatewayClass)).toBe(false)
    expect(mayWrite(held(scope('view')), undefined, gatewayClass)).toBe(false)
  })

  it('is refused in read-only mode, which lowers edit to view and sends no team groups', () => {
    const lowered = { ...scope('view'), team_groups: [] }
    expect(mayWrite(held(lowered), undefined, gatewayClass)).toBe(false)
  })

  it('is no other kind', () => {
    const kinds = [
      'nodes',
      'namespaces',
      'persistentvolumes',
      'storageclasses',
      'crd:cert-manager.io/v1/clusterissuers',
      'crd:x.networking.istio.io/v1/things',
    ] as const
    for (const kind of kinds) expect(mayWrite(held(scope('edit')), undefined, kind)).toBe(false)
  })
})

describe('a team group', () => {
  const team = (...namespaces: string[]) => ({ ...scope('view', ...namespaces), team_groups: ['pay'] })

  it('leaves a write to the cluster, only where the group is asserted', () => {
    const access = held(team('a'), scope('view'))
    expect(mayWrite(access, 'a')).toBe(true)
    expect(mayWrite(access, 'b')).toBe(false)
    expect(mayWrite(access)).toBe(false)
    expect(mayWrite(held(team()))).toBe(true)
  })

  it('raises no role', () => {
    expect(roleAt(held(team()))).toBe('view')
    expect(holdsEdit(held(team()), 'a')).toBe(false)
    expect(holdsEdit(held(scope('edit', 'a')), 'a')).toBe(true)
  })

  it('counts for nothing when none is sent, as in read-only mode', () => {
    expect(mayWrite(held({ ...scope('view'), team_groups: [] }), 'a')).toBe(false)
  })

  it('ends with its scope', () => {
    const past = new Date(Date.now() - 1).toISOString()
    expect(mayWrite(held(scope('view'), { ...team('a'), expires_at: past }), 'a')).toBe(false)
  })
})

describe('a custom grant', () => {
  const custom = (team_groups: string[]) => ({
    k8s_role: 'custom' as const,
    namespaces: ['shipping'],
    scopes: [{ role: 'custom' as const, namespaces: ['shipping'], source: 'group', team_groups }],
  })

  it('offers a write where its team is asserted, for the cluster to decide', () => {
    expect(mayWrite(custom(['kubemg:g:shipping']), 'shipping')).toBe(true)
    expect(mayWrite(custom(['kubemg:g:shipping']), 'other')).toBe(false)
  })

  it('offers nothing while the team is withheld, and is never edit', () => {
    expect(mayWrite(custom([]), 'shipping')).toBe(false)
    expect(holdsEdit(custom(['kubemg:g:shipping']), 'shipping')).toBe(false)
  })
})
