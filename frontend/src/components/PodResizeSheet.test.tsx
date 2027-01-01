/**
 * @vitest-environment jsdom
 */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import type { Cluster, Pod } from '../api/types'
import { ConfirmProvider } from '../state/ConfirmProvider'
import { ResultContext } from '../state/result-context'
import { PodResizeSheet } from './PodResizeSheet'
import { ResourceDetailDrawer } from './ResourceDetailDrawer'

const sent: unknown[][] = []
let answer: () => Promise<unknown>
let operations: { resize: boolean; containers: boolean }

vi.mock('../api/client', async (original) => {
  const actual = await original<typeof import('../api/client')>()
  return {
    // Everything else waits: what is asserted is this sheet and its button.
    ...Object.fromEntries(
      Object.entries(actual).map(([name, value]) => [
        name,
        name.startsWith('fetch') ? () => new Promise(() => {}) : value,
      ]),
    ),
    fetchPodOperations: async () => operations,
    resizePod: (...args: unknown[]) => {
      sent.push(args)
      return answer()
    },
    errorMessage: (err: unknown) => (err as Error).message,
  }
})

const cluster = {
  id: 7,
  name: 'prod',
  connection_mode: 'agent',
  k8s_role: 'edit',
  namespaces: [] as string[],
} as Cluster

const container = (name: string, over: object = {}) => ({
  name,
  image: `${name}:1`,
  ready: true,
  restarts: 0,
  state: 'running',
  cpu_request_millicores: 250,
  cpu_limit_millicores: 0,
  memory_request_bytes: 256 * 1024 ** 2,
  memory_limit_bytes: 512 * 1024 ** 2,
  ...over,
})

const pod: Pod = {
  name: 'checkout-7f9',
  namespace: 'shop',
  phase: 'Running',
  node: 'node-1',
  ready: 2,
  total: 2,
  restarts: 0,
  created_at: '2026-01-01T00:00:00Z',
  containers: [container('app', { resize_restarts: ['memory'] }), container('sidecar')],
  ephemeral_containers: [],
  owner: { kind: 'Deployment', name: 'checkout' },
}

const field = (label: string) => screen.getByLabelText<HTMLInputElement>(label)
const submit = () => screen.getByRole<HTMLButtonElement>('button', { name: 'Resize' })
const type = (label: string, value: string) => fireEvent.change(field(label), { target: { value } })

const sheet = (onClose: () => void = () => {}) =>
  render(
    <ResultContext.Provider value={() => {}}>
      <PodResizeSheet cluster={cluster} pod={pod} onClose={onClose} />
    </ResultContext.Provider>,
  )

beforeEach(() => {
  sent.length = 0
  operations = { resize: true, containers: false }
  answer = async () => ({ message: 'The node was asked to resize app' })
})
afterEach(cleanup)

it('sends only the values that changed, and closes', async () => {
  const onClose = vi.fn()
  sheet(onClose)
  expect(field('CPU request').value).toBe('250m')
  expect(submit().disabled).toBe(true)

  type('CPU request', '500m')
  fireEvent.click(submit())
  await waitFor(() => expect(onClose).toHaveBeenCalled())
  expect(sent).toEqual([[7, 'checkout-7f9', 'shop', 'app', { cpu_request: '500m' }]])
})

it('says a change restarts the container only where its policy does', () => {
  sheet()
  expect(screen.getByText(/starts with the Deployment/)).toBeTruthy()
  type('CPU request', '500m')
  expect(screen.queryByText(/restarts when/)).toBeNull()
  type('Memory limit', '1Gi')
  expect(screen.getByText(/restarts when its memory changes/)).toBeTruthy()

  fireEvent.change(screen.getByLabelText('Container'), { target: { value: 'sidecar' } })
  expect(field('Memory limit').value).toBe('512Mi')
  type('Memory limit', '1Gi')
  expect(screen.queryByText(/restarts when/)).toBeNull()
})

it('stays open on a refusal, in the cluster’s words', async () => {
  answer = async () => {
    throw new Error('Pod QOS Class may not change as a result of resizing')
  }
  const onClose = vi.fn()
  sheet(onClose)
  type('CPU request', '500m')
  fireEvent.click(submit())
  expect(await screen.findByText(/QOS Class may not change/)).toBeTruthy()
  expect(onClose).not.toHaveBeenCalled()
  expect(submit().disabled).toBe(false)
})

const drawer = (on: number, row: Pod) =>
  render(
    <MemoryRouter>
      <ResultContext.Provider value={() => {}}>
        <ConfirmProvider>
          <ResourceDetailDrawer
            cluster={{ ...cluster, id: on }}
            target={{ kind: 'pods', label: 'Pod', name: row.name, namespace: row.namespace, pod: row }}
            onClose={() => {}}
          />
        </ConfirmProvider>
      </ResultContext.Provider>
    </MemoryRouter>,
  )

it('is offered on a running pod of a cluster that serves it', async () => {
  drawer(21, pod)
  fireEvent.click(await screen.findByRole('button', { name: 'Resize' }))
  expect(screen.getByRole('dialog', { name: /Resize pod/ })).toBeTruthy()
})

it('is absent on a cluster that does not serve it, and on a pod that is not running', async () => {
  operations = { resize: false, containers: false }
  drawer(22, pod)
  await new Promise((done) => setTimeout(done, 20))
  expect(screen.queryByRole('button', { name: 'Resize' })).toBeNull()
  cleanup()
  operations = { resize: true, containers: false }
  drawer(23, { ...pod, phase: 'Pending' })
  await new Promise((done) => setTimeout(done, 20))
  expect(screen.queryByRole('button', { name: 'Resize' })).toBeNull()
})
