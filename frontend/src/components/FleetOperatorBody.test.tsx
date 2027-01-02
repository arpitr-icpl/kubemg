/**
 * @vitest-environment jsdom
 */
import { MemoryRouter } from 'react-router'
import { cleanup, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { FleetOperatorBody } from './FleetOperatorBody'
import { fetchNodeMetrics } from '../api/client'
import type { Cluster, NodeMetrics } from '../api/types'
import { FLEET_READS_AT_ONCE } from '../lib/fanOut'

vi.mock('../api/client', async (original) => ({
  ...(await original<typeof import('../api/client')>()),
  fetchAudit: () => Promise.resolve({ events: [] }),
  fetchNodeMetrics: vi.fn(),
}))

const read = vi.mocked(fetchNodeMetrics)

function cluster(id: number, over: Partial<Cluster> = {}): Cluster {
  return {
    id,
    name: `cluster-${id}`,
    environment: 'prod',
    status: 'healthy',
    connection_mode: 'agent',
    agent_attached: true,
    ...over,
  } as Cluster
}

function metrics(percent: number): NodeMetrics {
  return {
    available: true,
    nodes: [],
    summary: {
      cpu_millicores: percent, cpu_capacity_millicores: 100, cpu_percent: percent,
      memory_bytes: percent, memory_capacity_bytes: 100, memory_percent: percent,
    },
  } as unknown as NodeMetrics
}

const body = (clusters: Cluster[]) => (
  <MemoryRouter>
    <FleetOperatorBody clusters={clusters} counts={{} as never} />
  </MemoryRouter>
)

const rows = () =>
  within(screen.getByRole('list', { name: 'Capacity by cluster' })).getAllByRole('listitem')

beforeEach(() => read.mockReset())
afterEach(cleanup)

describe('Fleet capacity', () => {
  it('shows every cluster, a bounded number read at a time', async () => {
    let open = 0
    let most = 0
    read.mockImplementation(async () => {
      most = Math.max(most, ++open)
      await new Promise((resolve) => setTimeout(resolve, 0))
      open--
      return metrics(40)
    })

    render(body(Array.from({ length: 30 }, (_, index) => cluster(index + 1))))

    await waitFor(() => expect(screen.getAllByRole('meter', { name: 'CPU' })).toHaveLength(30))
    expect(rows()).toHaveLength(30)
    expect(read).toHaveBeenCalledTimes(30)
    expect(most).toBe(FLEET_READS_AT_ONCE)
    expect(screen.queryByText(/more not read/)).toBeNull()
  })

  it('tells a failed read, a missing metrics-server and no agent apart', async () => {
    read.mockImplementation((id) =>
      id === 1
        ? Promise.reject(new Error('tunnel closed'))
        : Promise.resolve({ ...metrics(0), available: false }),
    )

    render(body([cluster(1), cluster(2), cluster(3, { agent_attached: false })]))
    expect(rows()[0].textContent).toContain('Reading…')

    await waitFor(() => expect(rows()[0].textContent).toContain('Could not be read'))
    await waitFor(() => expect(rows()[1].textContent).toContain('No metrics-server'))
    expect(rows()[2].textContent).toContain('Not connected')
    expect(read).toHaveBeenCalledTimes(2)
  })

  it('asks only the cluster that joined, not the ones already read', async () => {
    read.mockResolvedValue(metrics(40))
    const view = render(body([cluster(1), cluster(2)]))
    await waitFor(() => expect(screen.getAllByRole('meter', { name: 'CPU' })).toHaveLength(2))

    view.rerender(body([cluster(1), cluster(2), cluster(3)]))
    await waitFor(() => expect(screen.getAllByRole('meter', { name: 'CPU' })).toHaveLength(3))
    expect(read.mock.calls.map(([id]) => id)).toEqual([1, 2, 3])
  })
})
