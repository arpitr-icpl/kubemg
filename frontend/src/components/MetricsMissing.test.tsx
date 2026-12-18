/**
 * @vitest-environment jsdom
 */
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { compareMetrics, fetchObservability, queryMetrics } from '../api/client'
import type { Cluster } from '../api/types'
import { MetricComparison } from './MetricComparison'
import { MetricsChart } from './MetricsChart'
import { MetricsPair } from './MetricsMissing'

/*
 * A cluster with no metrics datasource is asked nothing: each question would be
 * a refused row in the audit trail and a frame that flashes first.
 */

vi.mock('../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../api/client')>()),
  fetchObservability: vi.fn(),
  queryMetrics: vi.fn(() => new Promise(() => {})),
  compareMetrics: vi.fn(() => new Promise(() => {})),
}))

// The read cache outlives a test, so each one reads a cluster of its own.
let id = 100
const next = () => ({ id: ++id, name: 'minikube' }) as Cluster

beforeEach(() => vi.clearAllMocks())
afterEach(cleanup)

function sources(...kinds: string[]) {
  vi.mocked(fetchObservability).mockResolvedValue({
    sources: kinds.map((kind) => ({ kind, enabled: true })),
  } as unknown as Awaited<ReturnType<typeof fetchObservability>>)
}

describe('without a metrics datasource', () => {
  it('says once what is missing, and never asks', async () => {
    sources('logs')
    const cluster = next()
    render(
      <MetricsPair cluster={cluster} onConfigure={() => {}}>
        <MetricsChart cluster={cluster} title="CPU" metric="cluster_cpu" />
        <MetricsChart cluster={cluster} title="Memory" metric="cluster_memory" />
      </MetricsPair>,
    )
    expect(await screen.findByText('Metrics are not connected')).toBeTruthy()
    expect(screen.getByRole('heading').textContent).toBe('CPU and memory history')
    expect(screen.getAllByRole('button')).toHaveLength(1)
    expect(queryMetrics).not.toHaveBeenCalled()
  })

  it('names the namespace table and says what it needs', async () => {
    sources()
    render(<MetricComparison cluster={next()} kinds={[{ kind: 'cluster_cpu_by_namespace', label: 'CPU' }]} />)
    expect(await screen.findByRole('heading', { name: 'Top namespaces' })).toBeTruthy()
    expect(screen.getByText(/read from a metrics datasource/)).toBeTruthy()
    expect(compareMetrics).not.toHaveBeenCalled()
  })
})

describe('with one', () => {
  it('asks', async () => {
    sources('metrics')
    const cluster = next()
    render(<MetricsChart cluster={cluster} title="CPU" metric="cluster_cpu" />)
    await waitFor(() => expect(queryMetrics).toHaveBeenCalledTimes(1))
  })
})
