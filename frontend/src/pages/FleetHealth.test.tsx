/**
 * @vitest-environment jsdom
 */
import { MemoryRouter } from 'react-router'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { fetchClusterHealth } from '../api/client'
import type { Cluster, ClusterHealth } from '../api/types'
import { ClustersContext } from '../state/clusters-context'
import { FleetHealth } from './FleetHealth'

vi.mock('../api/client', async (original) => ({
  ...(await original<typeof import('../api/client')>()),
  fetchClusterHealth: vi.fn(),
}))
vi.mock('../components/AppShell', () => ({
  AppShell: ({ actions, children }: { actions: React.ReactNode; children: React.ReactNode }) => (
    <main>
      {actions}
      {children}
    </main>
  ),
}))

const read = vi.mocked(fetchClusterHealth)

const names = ['clear', 'away', 'full', 'silent']
const clusters = names.map(
  (name, index) =>
    ({ id: index + 1, name, environment: 'prod', connection_mode: 'agent', agent_attached: true }) as Cluster,
)

function health(over: {
  volumes?: Partial<ClusterHealth['volumes']>
  alerts?: Partial<ClusterHealth['alerts']>
  scoped?: boolean
}): ClusterHealth {
  return {
    scoped: over.scoped ?? false,
    volumes: { state: 'clear', over: 0, critical: 0, reporting: 4, bound: 4, items: [], ...over.volumes },
    alerts: { state: 'clear', critical: 0, warning: 0, info: 0, muted: 0, items: [], ...over.alerts },
  }
}

const ANSWERS: Record<number, () => Promise<ClusterHealth>> = {
  1: () => Promise.resolve(health({ scoped: true, volumes: { bound: 6 } })),
  2: () => Promise.reject({ isAxiosError: true, response: { data: { error: 'the agent is not connected' } } }),
  3: () =>
    Promise.resolve(
      health({
        volumes: {
          state: 'problem',
          over: 23,
          critical: 1,
          items: [{ namespace: 'shop', name: 'data', used_percent: 98.2, of: 'inodes', critical: true }],
        },
      }),
    ),
  4: () =>
    Promise.resolve(health({ alerts: { state: 'unknown', reason: 'Alertmanager holds no alert at all.' } })),
}

beforeEach(() => {
  read.mockReset()
  read.mockImplementation((id) => ANSWERS[id]())
})
afterEach(cleanup)

function draw(fleet = clusters) {
  render(
    <MemoryRouter>
      <ClustersContext.Provider
        value={{ clusters: fleet, loading: false, error: null, selected: null, select: () => {}, reload: async () => {} }}
      >
        <FleetHealth />
      </ClustersContext.Provider>
    </MemoryRouter>,
  )
}

const line = (name: string) => screen.getByRole('link', { name }).closest('tr') as HTMLTableRowElement
const settled = () => waitFor(() => expect(screen.getByRole('button', { name: 'Refresh' })).toBeTruthy())

it('never draws a cluster it could not read as clear', async () => {
  draw()
  await settled()
  expect(line('away').textContent).toContain('Unknown')
  expect(line('away').textContent).toContain('the agent is not connected')
  // One half unknown: the cluster is not among the clear ones.
  expect(line('silent').textContent).toContain('None filling up')
  expect(line('silent').textContent).toContain('Alertmanager holds no alert at all.')
  // The tiles come before the table, so the first match is the tile.
  const tile = (label: string) => screen.getAllByText(label)[0].parentElement?.textContent
  expect(tile('Unknown')).toMatch(/2/)
  expect(tile('Clear')).toMatch(/1/)
  expect(tile('Need attention')).toMatch(/1/)
})

it('puts what needs somebody first once every cluster has answered', async () => {
  draw()
  await settled()
  const order = screen.getAllByRole('link').map((link) => link.textContent)
  expect(order).toEqual(['full', 'away', 'silent', 'clear'])
})

it('says whose namespaces an answer covers and which claims report nothing', async () => {
  draw()
  await settled()
  expect(line('clear').textContent).toContain('Your namespaces only')
  expect(line('clear').textContent).toContain('2 of 6 bound claims report no usage')
  expect(line('full').textContent).not.toContain('Your namespaces only')
})

it('names the worst volumes and counts the rest', async () => {
  draw()
  await settled()
  fireEvent.click(screen.getByRole('button', { name: 'What is wrong on full' }))
  const claim = screen.getByRole('link', { name: 'shop/data' })
  expect(claim.getAttribute('href')).toBe('/clusters/3/persistentvolumeclaims?ns=shop')
  const details = within(claim.closest('tr') as HTMLTableRowElement)
  expect(details.getByText('98.2% of inodes')).toBeTruthy()
  expect(details.getByText('22 more')).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'What is wrong on away' })).toBeNull()
})

it('reads every cluster again on Refresh', async () => {
  draw()
  await settled()
  fireEvent.click(screen.getByRole('button', { name: 'Refresh' }))
  await waitFor(() => expect(read).toHaveBeenCalledTimes(8))
  await settled()
})

it('says there is nothing to show without a cluster', () => {
  draw([])
  expect(screen.getByText('No clusters to show')).toBeTruthy()
  expect(read).not.toHaveBeenCalled()
})
