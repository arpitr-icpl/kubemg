/**
 * @vitest-environment jsdom
 */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import type { Cluster, Pod } from '../api/types'
import { ConfirmProvider } from '../state/ConfirmProvider'
import { type ResultReport, ResultContext } from '../state/result-context'
import { PodContainerSheet } from './PodContainerSheet'
import { PodOverview } from './PodPanels'

const added: unknown[][] = []
const removed: unknown[][] = []
let refuse: string | null

vi.mock('../api/client', async (original) => {
  const actual = await original<typeof import('../api/client')>()
  // The logs are named inside the call: this runs before they are declared.
  const act = (log: () => unknown[][]) => async (...args: unknown[]) => {
    log().push(args)
    if (refuse) throw new Error(refuse)
    return { message: 'done' }
  }
  return {
    ...Object.fromEntries(
      Object.entries(actual).map(([name, value]) => [
        name,
        name.startsWith('fetch') ? () => new Promise(() => {}) : value,
      ]),
    ),
    addPodContainer: act(() => added),
    removePodContainer: act(() => removed),
    errorMessage: (err: unknown) => (err as Error).message,
  }
})

const cluster = { id: 7, name: 'prod' } as Cluster
const container = (name: string) => ({
  name,
  image: `${name}:1`,
  ready: true,
  restarts: 0,
  state: 'running',
  cpu_request_millicores: 0,
  cpu_limit_millicores: 0,
  memory_request_bytes: 0,
  memory_limit_bytes: 0,
})
const pod = (...names: string[]): Pod => ({
  name: 'checkout-7f9',
  namespace: 'shop',
  phase: 'Running',
  node: 'node-1',
  ready: names.length,
  total: names.length,
  restarts: 0,
  created_at: '2026-01-01T00:00:00Z',
  containers: names.map(container),
  ephemeral_containers: [],
})

const reports: ResultReport[] = []
const show = (ui: React.ReactNode) =>
  render(
    <ResultContext.Provider value={(result) => reports.push(result)}>
      <ConfirmProvider>{ui}</ConfirmProvider>
    </ResultContext.Provider>,
  )
const type = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } })
const submit = () => screen.getByRole<HTMLButtonElement>('button', { name: 'Add container' })

beforeEach(() => {
  added.length = removed.length = reports.length = 0
  refuse = null
})
afterEach(cleanup)

it('adds a container with only what was filled in', async () => {
  const onClose = vi.fn()
  show(<PodContainerSheet cluster={cluster} pod={pod('app')} onClose={onClose} />)
  expect(screen.getByText(/alpha feature/)).toBeTruthy()
  expect(submit().disabled).toBe(true)
  type('Name', 'tools')
  type('Image', ' busybox:1.36 ')
  type('Command', 'sleep\n3600\n')
  type('Memory limit', '64Mi')
  fireEvent.click(submit())
  await waitFor(() => expect(onClose).toHaveBeenCalled())
  expect(added).toEqual([
    [7, 'checkout-7f9', 'shop', {
      container: 'tools',
      image: 'busybox:1.36',
      command: ['sleep', '3600'],
      memory_limit: '64Mi',
    }],
  ])
})

it('does not send a name the pod has, or one Kubernetes refuses', () => {
  show(<PodContainerSheet cluster={cluster} pod={pod('app')} onClose={() => {}} />)
  type('Image', 'busybox:1.36')
  for (const name of ['app', 'Tools', 'a_b', '-a']) {
    type('Name', name)
    expect(submit().disabled).toBe(true)
  }
  type('Name', 'tools')
  expect(submit().disabled).toBe(false)
})

it('stays open on a refusal, in the cluster’s words', async () => {
  refuse = 'Pod QOS Class may not change'
  const onClose = vi.fn()
  show(<PodContainerSheet cluster={cluster} pod={pod('app')} onClose={onClose} />)
  type('Name', 'tools')
  type('Image', 'busybox:1.36')
  fireEvent.click(submit())
  expect(await screen.findByText(/QOS Class/)).toBeTruthy()
  expect(onClose).not.toHaveBeenCalled()
})

const changes = { onAdd: vi.fn(), onRemoving: vi.fn() }

it('removes a container once asked twice', async () => {
  show(<PodOverview cluster={cluster} pod={pod('app', 'tools')} changes={changes} />)
  fireEvent.click(screen.getByRole('button', { name: 'Remove tools' }))
  expect(removed).toEqual([])
  fireEvent.click(await screen.findByRole('button', { name: 'Remove' }))
  await waitFor(() => expect(reports.map((entry) => entry.tone)).toEqual(['ok']))
  expect(removed).toEqual([[7, 'checkout-7f9', 'shop', 'tools']])
  expect(changes.onRemoving).toHaveBeenCalled()
})

it('reports a removal the cluster refused as one that did not happen', async () => {
  refuse = 'admission denied'
  show(<PodOverview cluster={cluster} pod={pod('app', 'tools')} changes={changes} />)
  fireEvent.click(screen.getByRole('button', { name: 'Remove tools' }))
  fireEvent.click(await screen.findByRole('button', { name: 'Remove' }))
  await waitFor(() => expect(reports).toHaveLength(1))
  expect(reports[0]).toMatchObject({ tone: 'error', body: 'admission denied' })
})

it('offers neither where the cluster does not, nor the last container', () => {
  show(<PodOverview cluster={cluster} pod={pod('app', 'tools')} />)
  expect(screen.queryByRole('button', { name: /Add container|Remove/ })).toBeNull()
  cleanup()
  show(<PodOverview cluster={cluster} pod={pod('app')} changes={changes} />)
  expect(screen.getByRole('button', { name: 'Add container' })).toBeTruthy()
  expect(screen.queryByRole('button', { name: /Remove/ })).toBeNull()
})
