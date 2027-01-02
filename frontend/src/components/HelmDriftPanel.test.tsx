/**
 * @vitest-environment jsdom
 */
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { completeHelmDrift, type DriftObject, type HelmDrift } from '../api/helmDrift'
import type { Cluster, HelmRelease } from '../api/types'
import { invalidateQueries } from '../lib/query'
import { HelmDriftPanel } from './HelmDriftPanel'

// The panel says what the next upgrade overwrites, and never lets something
// that could not be checked read as a pass.

let answer: HelmDrift

vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  fetchHelmDrift: () => Promise.resolve(answer),
}))

const release = { name: 'web', namespace: 'shop', revision: 3 } as HelmRelease

function object(name: string, over: Partial<DriftObject>): DriftObject {
  return { api_version: 'apps/v1', kind: 'Deployment', namespace: 'shop', name, status: 'in_sync', fields: [], ...over }
}

function report(status: HelmDrift['status'], objects: DriftObject[]): HelmDrift {
  const count = (wanted: string) => objects.filter((o) => o.status === wanted).length
  return completeHelmDrift({
    release, compared_revision: 3, status, objects, notices: [], checked_at: '2026-05-01T10:00:00Z',
    counts: {
      objects: objects.length, in_sync: count('in_sync'), extra: count('extra'), drifted: count('drifted'),
      unknown: count('unknown'), changed_fields: 0, missing_fields: 0, extra_fields: 0, expected_fields: 0,
    },
  })
}

beforeEach(() => invalidateQueries())
afterEach(cleanup)

const draw = () => render(<HelmDriftPanel cluster={{ id: 4, name: 'edge' } as Cluster} release={release} />)

describe('HelmDriftPanel', () => {
  it('shows both values and what the next upgrade does', async () => {
    answer = report('drifted', [
      object('web', {
        status: 'drifted',
        fields: [{
          path: 'spec.replicas', change: 'changed', declared: '2', live: '5', by: 'kubectl-scale', upgrade: 'overwrites',
        }],
      }),
      object('api', {}),
    ])
    draw()
    expect(await screen.findByText(/1 object differs from what revision 3 installed/)).toBeTruthy()
    const block = screen.getByRole('region', { name: 'Deployment web' })
    for (const words of ['spec.replicas', '2', '5', 'kubectl-scale', 'The next upgrade overwrites it']) {
      expect(block.textContent).toContain(words)
    }
    expect(screen.queryByRole('region', { name: 'Deployment api' })).toBeNull()
  })

  it('never calls an unreadable object in sync', async () => {
    answer = report('unknown', [object('web', { status: 'unknown', reason: 'deployments is forbidden' }), object('api', {})])
    draw()
    expect(await screen.findByText(/Drift is unknown: 1 object of 2 could not be checked/)).toBeTruthy()
    expect(screen.getByText('1 object could not be checked')).toBeTruthy()
    expect(screen.getByText('deployments is forbidden')).toBeTruthy()
    expect(screen.queryByText(/matche?s? what revision/)).toBeNull()
  })

  it('says how many are unknown even when there is drift', async () => {
    answer = report('drifted', [object('web', { status: 'drifted', absent: true }), object('api', { status: 'unknown', reason: 'x' })])
    draw()
    expect(await screen.findByText(/1 object differs.*1 object could not be checked/)).toBeTruthy()
    expect(screen.getByText(/It is not in the cluster/)).toBeTruthy()
  })

  it('names the last write through kubemg, where there was one', async () => {
    answer = report('drifted', [
      object('web', { status: 'drifted', absent: true, change: { username: 'alice', verb: 'delete', at: '2026-05-01T09:00:00Z' } }),
      object('api', { status: 'drifted', absent: true }),
    ])
    draw()
    const named = await screen.findByRole('region', { name: 'Deployment web' })
    expect(named.textContent).toMatch(/Last write through kubemg: alice, delete, .*ago\./)
    expect(screen.getByRole('region', { name: 'Deployment api' }).textContent).not.toContain('Last write')
  })

  it('says a value is withheld', async () => {
    answer = report('drifted', [
      object('creds', {
        kind: 'Secret', status: 'drifted',
        fields: [{ path: 'data.password', change: 'changed', hidden: true, upgrade: 'overwrites' }],
      }),
    ])
    draw()
    expect(await screen.findByText(/may hold a credential/)).toBeTruthy()
  })

  it('folds an expected difference and still counts it', async () => {
    answer = report('in_sync', [
      object('web', {
        fields: [{
          path: 'spec.replicas', change: 'changed', declared: '2', live: '5', upgrade: 'overwrites',
          expected: 'An autoscaler sets this.',
        }],
      }),
    ])
    draw()
    expect(await screen.findByText(/The 1 object matches/)).toBeTruthy()
    expect(screen.getByText('1 object with expected differences')).toBeTruthy()
    expect(screen.getByText(/An autoscaler sets this/)).toBeTruthy()
    expect(screen.queryByRole('region')).toBeNull()
  })

  it('says so when the next upgrade stops on an expected difference', async () => {
    answer = report('in_sync', [
      object('web', {
        fields: [{
          path: 'spec.replicas', change: 'changed', declared: '2', live: '5', upgrade: 'conflicts',
          expected: 'An autoscaler sets this.',
        }],
      }),
    ])
    draw()
    expect((await screen.findByText(/An autoscaler sets this/)).textContent).toMatch(/conflict/)
  })
})
