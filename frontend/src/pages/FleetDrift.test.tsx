/**
 * @vitest-environment jsdom
 */
import { MemoryRouter } from 'react-router'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { completeFleetDrift, type FleetDrift as Answer, type FleetDriftRelease } from '../api/helmDrift'
import { invalidateQueries } from '../lib/query'
import { FleetDrift } from './FleetDrift'

let answer: Answer
const opened = vi.fn()

vi.mock('../api/client', async (original) => ({
  ...(await original<typeof import('../api/client')>()),
  fetchFleetDrift: () => Promise.resolve(answer),
}))
vi.mock('../components/AppShell', () => ({
  AppShell: ({ children }: { children: React.ReactNode }) => <main>{children}</main>,
}))
vi.mock('../components/HelmDriftPanel', () => ({
  HelmDriftPanel: (props: unknown) => {
    opened(props)
    return <p>live check</p>
  },
}))
vi.mock('../state/auth-context', () => ({ useAuth: () => ({ user: { role: 'admin' } }) }))

function release(name: string, over: Partial<FleetDriftRelease>): FleetDriftRelease {
  return {
    cluster_id: 1, namespace: 'shop', name, chart_name: name, chart_version: '1.0.0', revision: 2,
    compared_revision: 2, status: 'in_sync', objects: 4, unknown: 0, changed_fields: 0, missing_fields: 0,
    extra_fields: 0, drifted: [], ...over,
  }
}

beforeEach(() => {
  invalidateQueries()
  answer = completeFleetDrift({
    check_hours: 6,
    clusters: [
      { id: 1, name: 'edge', current: true, checked_at: '2026-05-01T10:00:00Z' },
      { id: 2, name: 'away', current: false, reason: 'The last check failed: the agent is not connected.' },
    ],
    releases: [
      release('same', {}),
      release('stale', { cluster_id: 2, status: 'unknown', last_status: 'in_sync' }),
      release('web', { status: 'drifted', drifted: ['Deployment/a', 'Deployment/b', 'Service/c', 'Secret/d'] }),
    ],
  })
})
afterEach(cleanup)

const draw = () =>
  render(
    <MemoryRouter>
      <FleetDrift />
    </MemoryRouter>,
  )

it('puts drift first and keeps matching releases behind their count', async () => {
  draw()
  expect(await screen.findByText('Deployment/a, Deployment/b, Service/c and 1 more')).toBeTruthy()
  const rows = screen.getAllByRole('row').map((row) => row.textContent ?? '')
  expect(rows[1]).toContain('web')
  expect(rows[2]).toContain('stale')
  expect(rows).toHaveLength(3)
  fireEvent.click(screen.getByRole('button', { name: 'Show 1 matching release' }))
  expect(screen.getByRole('button', { name: 'same' })).toBeTruthy()
})

it('says which cluster was not read, and never that its releases match', async () => {
  draw()
  expect(await screen.findByText('Drift is unknown on 1 cluster')).toBeTruthy()
  expect(screen.getByText(/the agent is not connected/)).toBeTruthy()
  const row = screen.getByRole('button', { name: 'stale' }).closest('tr')
  expect(row?.textContent).toContain('Unknown')
  expect(row?.textContent).toContain('Last time: matches')
})

it('checks a release live when it is opened', async () => {
  draw()
  fireEvent.click(await screen.findByRole('button', { name: 'web' }))
  expect(screen.getByText('live check')).toBeTruthy()
  expect(opened).toHaveBeenCalledWith(
    expect.objectContaining({ cluster: { id: 1 }, release: expect.objectContaining({ name: 'web', namespace: 'shop' }) }),
  )
})

it('says the check is off rather than showing an empty fleet', async () => {
  answer = completeFleetDrift({ check_hours: 0, clusters: answer.clusters, releases: [] })
  draw()
  expect(await screen.findByText(/The background check is off/)).toBeTruthy()
  expect(screen.queryByText('No Helm release was found')).toBeNull()
})
