/**
 * @vitest-environment jsdom
 */
import { cleanup, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, describe, expect, it } from 'vitest'

import type { Cluster } from '../api/types'
import { ClusterUnavailable } from '../components/ClusterUnavailable'
import { ClusterSlab } from './ClusterSummary'

const cluster = {
  id: 3,
  name: 'payments',
  environment: 'prod',
  connection_mode: 'agent',
  status: 'healthy',
  agent_attached: true,
  agent_connected_at: '2026-01-01T00:00:00Z',
} as unknown as Cluster

afterEach(cleanup)

describe('ClusterSlab', () => {
  it('marks a reachable cluster with a tick and no words', () => {
    const { container } = render(<ClusterSlab cluster={cluster} busy={false} actions={null} />)
    expect(screen.getByRole('heading', { name: 'payments' })).toBeTruthy()
    expect(container.querySelectorAll('p')).toHaveLength(0)
  })

  it('says the state of one that is not', () => {
    const down = { ...cluster, status: 'unhealthy', agent_attached: false } as Cluster
    const up = render(<ClusterSlab cluster={cluster} busy={false} actions={null} />).container.textContent
    cleanup()
    const text = render(<ClusterSlab cluster={down} busy={false} actions={null} />).container.textContent
    expect(text).not.toBe(up)
  })
})

describe('ClusterUnavailable', () => {
  it('leads to the cluster it cannot read, and to the fleet for one it does not know', () => {
    render(
      <MemoryRouter>
        <ClusterUnavailable cluster={cluster} />
        <ClusterUnavailable cluster={null} />
      </MemoryRouter>,
    )
    expect(screen.getByRole('link', { name: 'Open cluster' }).getAttribute('href')).toBe('/clusters/3/dashboard')
    expect(screen.getByRole('link', { name: 'All clusters' }).getAttribute('href')).toBe('/')
  })
})
