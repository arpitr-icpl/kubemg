/**
 * @vitest-environment jsdom
 */
import type { ReactNode } from 'react'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { http } from '../api/client'
import { invalidateQueries } from '../lib/query'
import { MyApplication } from './MyApplication'
import { MyApplications } from './MyApplications'

vi.mock('../components/AppShell', () => ({
  AppShell: ({ title, children }: { title: string; children: ReactNode }) => (
    <main>
      <h1>{title}</h1>
      {children}
    </main>
  ),
}))

/** What each path answers. A function is called with the query it was asked with. */
let answers: Record<string, unknown>
const asked: string[] = []

const refused = (status: number, error: string) =>
  Object.assign(new Error('refused'), { isAxiosError: true, response: { status, data: { error } } })

beforeEach(() => {
  answers = {}
  asked.length = 0
  Element.prototype.scrollIntoView = () => {}
  vi.spyOn(http, 'get').mockImplementation(async (path, config) => {
    asked.push(path)
    const answer = answers[path]
    if (answer === undefined) return new Promise(() => {})
    const value = typeof answer === 'function' ? answer(config?.params ?? {}) : answer
    if (value instanceof Error) throw value
    return { data: value }
  })
})
afterEach(() => {
  cleanup()
  invalidateQueries()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

const cluster = (fields: object = {}) => ({
  cluster_id: 7,
  cluster_name: 'prod-eu',
  environment: 'prod',
  connected: true,
  namespaces: ['team'],
  level: 'logs',
  expires_at: null,
  pods: { ready: 2, total: 3 },
  ...fields,
})
const mine = (...clusters: object[]) => ({
  items: [{ id: 3, name: 'shop', description: 'The web shop', clusters }],
})
const container = (fields: object = {}) => ({
  name: 'web', ready: true, restarts: 0, state: 'running', reason: '', init: false, ...fields,
})
const pod = (fields: object = {}) => ({
  name: 'shop-0',
  namespace: 'team',
  phase: 'Running',
  ready: true,
  containers: [container()],
  created_at: new Date().toISOString(),
  workload: 'StatefulSet/shop',
  ...fields,
})

const MINE = '/my/applications'
const PODS = '/my/applications/3/clusters/7/pods'
const WORKLOADS = '/my/applications/3/clusters/7/workloads'

function open(path: string) {
  render(
    <MemoryRouter initialEntries={[path]}>
      <Routes>
        <Route path="/me/applications" element={<MyApplications />} />
        <Route path="/me/applications/:id/clusters/:cluster" element={<MyApplication />} />
      </Routes>
    </MemoryRouter>,
  )
}
const list = () => open('/me/applications')
const detail = (search = '') => open(`/me/applications/3/clusters/7${search}`)

it('draws one card for each cluster, with its environment, level and health', async () => {
  answers[MINE] = mine(
    cluster(),
    cluster({ cluster_id: 8, cluster_name: 'dev-eu', environment: 'dev', level: 'viewer', pods: null }),
    cluster({ cluster_id: 9, cluster_name: 'old-eu', connected: false, pods: null }),
  )
  list()
  expect(screen.getByText('Loading…')).toBeTruthy()
  const cards = await screen.findAllByRole('article')
  const read = (index: number) => within(cards[index])
  expect(read(0).getByText('Logs only')).toBeTruthy()
  expect(read(0).getByText('Prod')).toBeTruthy()
  expect(read(0).getByText('2 of 3 pods ready')).toBeTruthy()
  expect(read(0).getByRole('link', { name: 'shop on prod-eu' }).getAttribute('href')).toBe(
    '/me/applications/3/clusters/7',
  )
  expect(read(1).getByText('Viewer')).toBeTruthy()
  expect(read(1).getByText('Pod health unknown')).toBeTruthy()
  expect(read(2).getByText('Cluster disconnected')).toBeTruthy()
})

it('says when there are none, and shows a refusal instead of an empty page', async () => {
  answers[MINE] = { items: [] }
  list()
  expect(await screen.findByText('No applications yet')).toBeTruthy()
  cleanup()
  invalidateQueries()

  answers[MINE] = refused(503, 'The database is not ready.')
  list()
  expect((await screen.findByRole('alert')).textContent).toContain('The database is not ready.')
  expect(screen.queryByText('No applications yet')).toBeNull()
})

it('does not offer or read workloads for Logs only, even when the address asks', async () => {
  answers[MINE] = mine(cluster())
  answers[PODS] = { items: [pod({ ready: false, containers: [container({ ready: false, restarts: 4, state: 'waiting', reason: 'CrashLoopBackOff' })] })] }
  detail('?view=workloads')
  expect(await screen.findByText('CrashLoopBackOff')).toBeTruthy()
  expect(screen.getByText('0 of 1 containers ready')).toBeTruthy()
  expect(screen.getByText('StatefulSet/shop')).toBeTruthy()
  expect(screen.getByText('4 restarts')).toBeTruthy()
  expect(screen.queryByRole('tab')).toBeNull()
  expect(asked).not.toContain(WORKLOADS)
})

it('shows a Viewer the workloads, and a missing count as missing', async () => {
  answers[MINE] = mine(cluster({ level: 'viewer' }))
  answers[PODS] = { items: [] }
  answers[WORKLOADS] = {
    items: [
      { kind: 'Deployment', name: 'shop', namespace: 'team', desired: 3, ready: 1, images: ['shop:2'], created_at: '2026-01-01T00:00:00Z' },
      { kind: 'CronJob', name: 'tidy', namespace: 'team', desired: null, ready: null, images: [], created_at: '2026-01-01T00:00:00Z' },
    ],
  }
  detail()
  expect(await screen.findByText('No pods are running')).toBeTruthy()
  fireEvent.click(screen.getByRole('tab', { name: 'Workloads' }))
  expect(await screen.findByText('1 of 3 ready')).toBeTruthy()
  expect(screen.getByText('shop:2')).toBeTruthy()
  expect(screen.getByText('No ready count')).toBeTruthy()
})

it('follows an empty page to the next, and says when it stopped short', async () => {
  answers[MINE] = mine(cluster())
  answers[PODS] = (params: { continue?: string }) =>
    params.continue === 'next' ? { items: [pod()], continue: '' } : { items: [], continue: 'next' }
  detail()
  expect(await screen.findByText('shop-0')).toBeTruthy()
  expect(screen.queryByText(/Not every pod/)).toBeNull()
  cleanup()
  invalidateQueries()

  answers[PODS] = { items: [], continue: 'same' }
  detail()
  expect(await screen.findByText(/Not every pod/)).toBeTruthy()
  expect(screen.queryByText('No pods are running')).toBeNull()
})

it('reads nothing from a disconnected cluster', async () => {
  answers[MINE] = mine(cluster({ connected: false, pods: null }))
  detail()
  expect(await screen.findByText('prod-eu is not connected')).toBeTruthy()
  expect(asked).not.toContain(PODS)
})

it('shows the reason a pod list was refused', async () => {
  answers[MINE] = mine(cluster())
  answers[PODS] = refused(403, 'The owner of these pods could not be read.')
  detail()
  expect((await screen.findByRole('alert')).textContent).toContain(
    'The owner of these pods could not be read.',
  )
  expect(screen.queryByText('No pods are running')).toBeNull()
})

it('answers another application the way it answers one that does not exist', async () => {
  answers[MINE] = { items: [] }
  detail()
  expect(await screen.findByText('Application not found')).toBeTruthy()
  expect(asked).toEqual([MINE])
})

it('reads the log of the chosen container, and of its previous run', async () => {
  answers[MINE] = mine(cluster())
  answers[PODS] = {
    items: [
      pod({ containers: [container({ name: 'wait', init: true }), container(), container({ name: 'proxy', restarts: 2 })] }),
    ],
  }
  const read = vi.fn(async (_url: string) => new Response('hello'))
  vi.stubGlobal('fetch', read)
  const last = () => new URL(read.mock.calls.at(-1)![0], 'http://kubemg.test')

  detail()
  fireEvent.click(await screen.findByRole('button', { name: 'Logs of shop-0' }))
  const sheet = within(await screen.findByRole('dialog'))
  expect(await sheet.findByText('hello')).toBeTruthy()
  expect(last().pathname).toBe('/api/v1/my/applications/3/clusters/7/pods/shop-0/logs')
  expect(Object.fromEntries(last().searchParams)).toEqual({ namespace: 'team', tail: '500', container: 'web' })
  expect(sheet.getByText('shop · prod-eu · team')).toBeTruthy()
  // This container never restarted, so there is no earlier run to offer.
  expect(sheet.queryByRole('button', { name: 'Previous run' })).toBeNull()

  fireEvent.change(sheet.getByLabelText('Container'), { target: { value: 'proxy' } })
  await waitFor(() => expect(last().searchParams.get('container')).toBe('proxy'))
  fireEvent.click(sheet.getByRole('button', { name: 'Previous run' }))
  await waitFor(() => expect(last().searchParams.get('previous')).toBe('true'))
  expect(sheet.queryByRole('button', { name: 'Follow' })).toBeNull()

  fireEvent.click(sheet.getByRole('button', { name: 'Previous run' }))
  fireEvent.click(sheet.getByRole('button', { name: 'Follow' }))
  await waitFor(() => expect(last().searchParams.get('follow')).toBe('true'))
})

it('offers no container to choose where there is one', async () => {
  answers[MINE] = mine(cluster())
  answers[PODS] = { items: [pod()] }
  vi.stubGlobal('fetch', async () => new Response('hello'))
  detail()
  fireEvent.click(await screen.findByRole('button', { name: 'Logs of shop-0' }))
  const sheet = within(await screen.findByRole('dialog'))
  expect(await sheet.findByText('hello')).toBeTruthy()
  expect(sheet.queryByLabelText('Container')).toBeNull()
})

it('shows the refusal of a log without the JSON around it', async () => {
  answers[MINE] = mine(cluster())
  answers[PODS] = { items: [pod()] }
  vi.stubGlobal('fetch', async () => new Response('{"error":"You cannot read this pod."}', { status: 403 }))
  detail()
  fireEvent.click(await screen.findByRole('button', { name: 'Logs of shop-0' }))
  expect((await screen.findByRole('alert')).textContent).toBe('You cannot read this pod.')
})

it('reads the words out of a refusal that is also a Kubernetes Status', async () => {
  answers[MINE] = mine(cluster())
  answers[PODS] = { items: [pod()] }
  const body = {
    kind: 'Status', apiVersion: 'v1', metadata: {}, status: 'Failure', reason: 'Forbidden', code: 403,
    message: 'no access to this cluster', error: 'no access to this cluster',
  }
  vi.stubGlobal('fetch', async () => new Response(JSON.stringify(body), { status: 403 }))
  detail()
  fireEvent.click(await screen.findByRole('button', { name: 'Logs of shop-0' }))
  expect((await screen.findByRole('alert')).textContent).toBe('no access to this cluster')
})

it('says the same where the call is an ordinary one', async () => {
  answers[MINE] = mine(cluster())
  const failure = refused(403, 'no access to this cluster')
  Object.assign(failure.response.data, { kind: 'Status', message: 'no access to this cluster', code: 403 })
  answers[PODS] = failure
  detail()
  expect((await screen.findByRole('alert')).textContent).toContain('no access to this cluster')
})
