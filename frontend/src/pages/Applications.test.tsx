/**
 * @vitest-environment jsdom
 */
import type { ReactNode } from 'react'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { http } from '../api/client'
import { invalidateQueries } from '../lib/query'
import { Applications } from './Applications'

const confirm = vi.hoisted(() => vi.fn(async (_request: unknown) => true))
const report = vi.hoisted(() => vi.fn())

vi.mock('../components/AppShell', () => ({
  AppShell: ({ actions, children }: { actions: ReactNode; children: ReactNode }) => (
    <main>
      {actions}
      {children}
    </main>
  ),
}))
vi.mock('../state/confirm-context', () => ({ useConfirm: () => confirm }))
vi.mock('../state/result-context', () => ({ useResult: () => report }))
vi.mock('../state/clusters-context', () => ({
  useClusters: () => ({
    clusters: [
      { id: 7, name: 'prod-eu', environment: 'prod', connection_mode: 'agent', agent_attached: true },
      { id: 8, name: 'dev-eu', environment: 'dev', connection_mode: 'agent', agent_attached: true },
      { id: 9, name: 'direct-eu', environment: 'dev', connection_mode: 'direct', agent_attached: false },
    ],
  }),
}))

let answers: Record<string, unknown>
const sent: Array<{ method: string; path: string; body?: unknown }> = []
let refusals: Record<string, Error>

const refused = (status: number, data: object) =>
  Object.assign(new Error('refused'), { isAxiosError: true, response: { status, data } })

beforeEach(() => {
  sent.length = 0
  refusals = {}
  confirm.mockClear()
  report.mockClear()
  answers = {
    '/users': { users: [{ id: 5, username: 'dana', is_active: true }] },
    '/groups': { groups: [{ id: 6, name: 'Support' }] },
    '/applications/3/access': { items: [] },
    '/clusters/7/resources/namespaces': { namespaces: [{ name: 'team' }], scoped: false },
  }
  vi.spyOn(http, 'get').mockImplementation(async (path) => {
    const answer = answers[path]
    if (answer === undefined) return new Promise(() => {})
    if (answer instanceof Error) throw answer
    return { data: answer }
  })
  const write = (method: string) => async (path: string, body?: unknown) => {
    sent.push({ method, path, body })
    if (refusals[`${method} ${path}`]) throw refusals[`${method} ${path}`]
    return { data: { id: 3, name: 'shop', description: '', targets: [], access_count: 0 } }
  }
  vi.spyOn(http, 'post').mockImplementation(write('POST'))
  vi.spyOn(http, 'put').mockImplementation(write('PUT'))
  vi.spyOn(http, 'patch').mockImplementation(write('PATCH'))
  vi.spyOn(http, 'delete').mockImplementation(write('DELETE'))
})
afterEach(() => {
  cleanup()
  invalidateQueries()
  vi.restoreAllMocks()
})

const target = (id: number, value: string, cluster = { id: 7, name: 'prod-eu', environment: 'prod' }) => ({
  id,
  cluster_id: cluster.id,
  cluster_name: cluster.name,
  environment: cluster.environment,
  namespace: 'team',
  kind: 'helm_release',
  value,
})
const DEV = { id: 8, name: 'dev-eu', environment: 'dev' }
const shop = (...targets: object[]) => ({
  items: [{ id: 3, name: 'shop', description: '', targets, access_count: 2, created_at: '' }],
})
const candidates = (fields: object = {}) => ({
  releases: [
    { name: 'shop', namespace: 'team', application: null },
    { name: 'pay', namespace: 'team', application: { id: 4, name: 'Payments' } },
  ],
  objects: [{ kind: 'StatefulSet', group: 'apps', name: 'cache', namespace: 'team' }],
  incomplete: false,
  reason: '',
  ...fields,
})

function draw(search = '') {
  render(
    <MemoryRouter initialEntries={[`/admin/applications${search}`]}>
      <Applications />
    </MemoryRouter>,
  )
}
const press = (name: string | RegExp) => fireEvent.click(screen.getByRole('button', { name }))
const type = (label: string, value: string) =>
  fireEvent.change(screen.getByLabelText(label), { target: { value } })

/** Chooses the namespace, which is all a first look takes; later ones press the button. */
async function find(answer: unknown = candidates()) {
  answers['/clusters/7/application-candidates'] = answer
  const again = screen.queryByRole('button', { name: 'Search again' })
  if (again) {
    fireEvent.click(again)
    return
  }
  await screen.findByRole('option', { name: 'team' })
  type('Namespace', 'team')
}

async function startCreating() {
  answers['/applications'] = { items: [] }
  draw()
  await screen.findByText('No applications yet')
  fireEvent.click(screen.getAllByRole('button', { name: 'Create application' })[0])
  return within(screen.getByRole('dialog'))
}
const looks = () =>
  vi.mocked(http.get).mock.calls.filter(([path]) => path.endsWith('/application-candidates'))

it('says when there are none, and shows a refusal as one', async () => {
  answers['/applications'] = { items: [] }
  draw()
  expect(await screen.findByText('No applications yet')).toBeTruthy()
  cleanup()
  invalidateQueries()

  answers['/applications'] = refused(403, { error: 'Administrators only.' })
  draw()
  expect((await screen.findByRole('alert')).textContent).toContain('Administrators only.')
  expect(screen.queryByText('No applications yet')).toBeNull()
})

it('creates an application from the ticked releases', async () => {
  const sheet = await startCreating()
  // A direct cluster cannot hold one.
  expect(sheet.queryByRole('option', { name: /direct-eu/ })).toBeNull()

  await find()
  const taken = await sheet.findByLabelText<HTMLInputElement>(/pay/)
  expect(taken.disabled).toBe(true)
  expect(sheet.getByText('Belongs to Payments')).toBeTruthy()
  fireEvent.click(sheet.getByLabelText('shop'))
  fireEvent.click(sheet.getByRole('button', { name: 'Create application' }))

  expect(await screen.findByRole('dialog', { name: /Who can see shop\?/ })).toBeTruthy()
  expect(sent).toEqual([
    { method: 'POST', path: '/applications', body: { name: 'shop', description: '' } },
    {
      method: 'PUT',
      path: '/applications/3/targets',
      body: { targets: [{ cluster_id: 7, namespace: 'team', kind: 'helm_release', value: 'shop' }] },
    },
  ])
})

it('names the application a release belongs to, and does not create a second one on retry', async () => {
  refusals['PUT /applications/3/targets'] = refused(409, {
    error: 'This release is taken.',
    application: { id: 4, name: 'Payments' },
  })
  const sheet = await startCreating()
  await find()
  fireEvent.click(await sheet.findByLabelText('shop'))
  fireEvent.click(sheet.getByRole('button', { name: 'Create application' }))

  const alert = await sheet.findByRole('alert')
  expect(alert.textContent).toBe(
    'What you ticked was not saved. This release is taken. It belongs to Payments.',
  )
  expect(report).not.toHaveBeenCalled()

  refusals = {}
  fireEvent.click(sheet.getByRole('button', { name: 'Save' }))
  expect(await screen.findByRole('dialog', { name: /Who can see shop\?/ })).toBeTruthy()
  expect(sent.filter((call) => call.method === 'POST')).toHaveLength(1)
})

it('makes an application of objects as well, listed after the releases', async () => {
  const sheet = await startCreating()
  type('Name', 'tools')
  await find(
    candidates({
      objects: [
        { kind: 'StatefulSet', group: 'apps', name: 'cache', namespace: 'team' },
        { kind: 'Pod', group: '', name: 'debug', namespace: 'team' },
      ],
    }),
  )
  fireEvent.click(await sheet.findByLabelText('cache StatefulSet (apps)'))
  fireEvent.click(sheet.getByLabelText('debug Pod'))
  expect(sheet.getAllByRole('group').map((group) => group.querySelector('legend')?.textContent)).toEqual([
    'Helm releases in team on prod-eu',
    'Other objects in team on prod-eu',
  ])
  fireEvent.click(sheet.getByRole('button', { name: 'Create application' }))
  expect(await screen.findByRole('dialog', { name: /Who can see shop\?/ })).toBeTruthy()
  expect(sent.at(-1)?.body).toEqual({
    targets: [
      { cluster_id: 7, namespace: 'team', kind: 'object', value: 'StatefulSet.apps/cache' },
      { cluster_id: 7, namespace: 'team', kind: 'object', value: 'Pod/debug' },
    ],
  })
})

it('offers objects where there are no releases, and says when there is neither', async () => {
  await startCreating()
  await find(candidates({ releases: [] }))
  expect(await screen.findByLabelText('cache StatefulSet (apps)')).toBeTruthy()
  expect(screen.queryByText(/Helm releases in/)).toBeNull()
  await find(candidates({ releases: [], objects: [] }))
  expect(await screen.findByText('Nothing to add in team on prod-eu')).toBeTruthy()
})

it('keeps an object of its own on the list, so one taken out can be ticked again', async () => {
  answers['/applications'] = shop(target(1, 'shop'), {
    ...target(2, 'Deployment.apps/worker'),
    kind: 'object',
  })
  draw()
  expect(await screen.findByText('worker')).toBeTruthy()
  press('Edit shop')
  await find()
  const box = () => screen.getByLabelText<HTMLInputElement>('worker Deployment (apps)')
  await screen.findByLabelText('worker Deployment (apps)')
  expect(box().checked).toBe(true)
  press('Remove Deployment (apps) worker on prod-eu')
  expect(box().checked).toBe(false)
  fireEvent.click(box())
  press('Save')
  await waitFor(() => expect(report).toHaveBeenCalled())
  // Back to what it was: nothing to ask about and nothing to send.
  expect(confirm).not.toHaveBeenCalled()
  expect(sent).toEqual([])
})

it('asks before a release is taken out, naming the cluster, and stops on no', async () => {
  answers['/applications'] = shop(target(1, 'shop'), target(2, 'shop-db'))
  confirm.mockResolvedValueOnce(false)
  draw()
  await screen.findByText('shop-db')
  press('Edit shop')
  press('Remove Helm release shop-db on prod-eu')
  press('Save')
  await waitFor(() => expect(confirm).toHaveBeenCalledTimes(1))
  expect(confirm.mock.calls[0][0]).toMatchObject({
    eyebrow: 'prod-eu',
    title: 'Remove shop-db from shop?',
  })
  expect(sent).toEqual([])
})

it('says access is not restored only when the last thing on a cluster goes', async () => {
  answers['/applications'] = shop(target(1, 'shop'), target(2, 'shop-db'), target(3, 'shop', DEV))
  confirm.mockResolvedValue(false)
  draw()
  await screen.findByText('shop-db')
  press('Edit shop')
  press('Remove Helm release shop-db on prod-eu')
  press('Save')
  await waitFor(() => expect(confirm).toHaveBeenCalledTimes(1))
  press('Remove Helm release shop on dev-eu')
  press('Save')
  await waitFor(() => expect(confirm).toHaveBeenCalledTimes(2))
  confirm.mockResolvedValue(true)
  const bodies = confirm.mock.calls.map(([request]) => (request as { body: string }).body)
  expect(bodies[0]).not.toContain('Adding it back')
  expect(bodies[1]).toContain('Adding it back does not restore their access on dev-eu.')
  expect(sent).toEqual([])
})

it('starts on Logs only in production, and again when the cluster changes back to it', async () => {
  answers['/applications'] = shop(target(1, 'shop'), target(2, 'shop', DEV))
  draw()
  fireEvent.click(await screen.findByRole('button', { name: /Access: 2/ }))
  expect(await screen.findByText('Nobody has access yet')).toBeTruthy()
  const level = () => screen.getByLabelText<HTMLSelectElement>('Level').value
  expect(level()).toBe('logs')
  type('Cluster', '8')
  expect(level()).toBe('viewer')
  type('Cluster', '7')
  expect(level()).toBe('logs')

  await screen.findByRole('option', { name: 'dana' })
  type('Level', 'viewer')
  type('Person', '5')
  type('Ends', 'date')
  type('End date', '2020-01-01T10:00')
  press('Give access')
  expect(await screen.findByText('Choose an end date in the future.')).toBeTruthy()
  expect(sent).toEqual([])

  type('End date', '2999-01-01T10:00')
  press('Give access')
  await waitFor(() => expect(report).toHaveBeenCalled())
  expect(sent).toEqual([
    {
      method: 'POST',
      path: '/applications/3/access',
      body: {
        cluster_id: 7,
        user_id: 5,
        level: 'viewer',
        expires_at: new Date('2999-01-01T10:00').toISOString(),
      },
    },
  ])
})

it('says what a repeated grant replaces, and removes one only after asking', async () => {
  answers['/applications'] = shop(target(1, 'shop'))
  answers['/applications/3/access'] = {
    items: [
      { id: 11, cluster_id: 7, cluster_name: 'prod-eu', user: null, group: { id: 6, name: 'Support' }, level: 'viewer', expires_at: null, created_at: '' },
    ],
  }
  draw()
  fireEvent.click(await screen.findByRole('button', { name: /Access: 2/ }))
  const people = within(await screen.findByRole('list', { name: 'People and groups' }))
  expect(people.getByText('Support')).toBeTruthy()
  await screen.findByRole('option', { name: 'dana' })
  press('Group')
  type('Group', '6')
  expect(screen.getByText(/This replaces Viewer/)).toBeTruthy()

  press('Remove Support on prod-eu')
  await waitFor(() =>
    expect(sent).toEqual([{ method: 'DELETE', path: '/applications/3/access/11', body: undefined }]),
  )
  expect(confirm.mock.calls[0][0]).toMatchObject({
    eyebrow: 'prod-eu',
    title: 'Remove Support from shop?',
  })
  await waitFor(() => expect(document.activeElement?.id).toBe('access-subject'))
})

it('does not call a failed read of the grants nobody', async () => {
  answers['/applications'] = shop(target(1, 'shop'))
  answers['/applications/3/access'] = refused(500, { error: 'The database did not answer.' })
  draw()
  fireEvent.click(await screen.findByRole('button', { name: /Access: 2/ }))
  expect((await screen.findByRole('alert')).textContent).toBe('The database did not answer.')
  expect(screen.queryByText('Nobody has access yet')).toBeNull()
})

it('lists what no application owns, and says when the list is short', async () => {
  answers['/applications'] = { items: [] }
  draw('?view=unowned')
  await find()
  const rows = within(await screen.findByRole('list', { name: 'Not in an application: team on prod-eu' }))
  expect(rows.getAllByRole('listitem').map((row) => row.textContent)).toEqual([
    'shopHelm release',
    'cacheStatefulSet (apps)',
  ])

  await find(candidates({ releases: [], objects: [], incomplete: true, reason: 'Jobs could not be read.' }))
  expect(await screen.findByText(/This list is not complete. Jobs could not be read./)).toBeTruthy()
  expect(screen.queryByText(/belongs to an application/)).toBeNull()
})

it('names it after the first thing ticked, until somebody types a name', async () => {
  const sheet = await startCreating()
  const name = () => sheet.getByLabelText<HTMLInputElement>('Name').value
  await find()
  fireEvent.click(await sheet.findByLabelText('cache StatefulSet (apps)'))
  expect(name()).toBe('cache')
  fireEvent.click(sheet.getByLabelText('shop'))
  expect(name()).toBe('cache')
  type('Name', 'Web shop')
  fireEvent.click(sheet.getByLabelText('cache StatefulSet (apps)'))
  expect(name()).toBe('Web shop')

  expect(sheet.queryByLabelText('Description')).toBeNull()
  fireEvent.click(sheet.getByRole('button', { name: 'Add a description' }))
  type('Description', 'Orders')
  fireEvent.click(sheet.getByRole('button', { name: 'Create application' }))
  await waitFor(() =>
    expect(sent[0]?.body).toEqual({ name: 'Web shop', description: 'Orders' }),
  )
})

it('looks when a namespace is chosen, and drops what was found when it changes', async () => {
  answers['/clusters/7/resources/namespaces'] = { namespaces: [{ name: 'team' }, { name: 'ops' }] }
  const sheet = await startCreating()
  expect(sheet.queryByRole('button', { name: /Search/ })).toBeNull()
  await find()
  await sheet.findByLabelText('shop')
  expect(looks()).toHaveLength(1)

  // No answer for the next one, so nothing may stay from the last.
  delete answers['/clusters/7/application-candidates']
  type('Namespace', 'ops')
  expect(sheet.queryByLabelText('shop')).toBeNull()
  await waitFor(() => expect(looks()).toHaveLength(2))
  type('Cluster', '8')
  expect(sheet.queryByRole('button', { name: /Search/ })).toBeNull()
})

it('lets the namespace be typed when the list cannot be read, and Enter only searches', async () => {
  answers['/clusters/7/resources/namespaces'] = refused(403, { error: 'Not allowed.' })
  answers['/clusters/7/application-candidates'] = candidates()
  const sheet = await startCreating()
  expect(await sheet.findByText('Not allowed. Type the name.')).toBeTruthy()
  const input = sheet.getByLabelText('Namespace')
  fireEvent.change(input, { target: { value: 'team' } })
  expect(looks()).toHaveLength(0)
  // False means the form was not submitted by it.
  expect(fireEvent.keyDown(input, { key: 'Enter' })).toBe(false)
  expect(await sheet.findByLabelText('shop')).toBeTruthy()
  expect(sent).toEqual([])
})

it('goes on to access after creating, on Logs only in production, and can be skipped', async () => {
  const sheet = await startCreating()
  await find()
  fireEvent.click(await sheet.findByLabelText('shop'))
  fireEvent.click(sheet.getByRole('button', { name: 'Create application' }))

  const access = within(await screen.findByRole('dialog', { name: /Who can see shop\?/ }))
  await access.findByRole('option', { name: 'dana' })
  // One cluster is no choice.
  expect(access.queryByLabelText('Cluster')).toBeNull()
  expect(access.getByText('prod-eu')).toBeTruthy()
  expect(access.getByLabelText<HTMLSelectElement>('Level').value).toBe('logs')
  fireEvent.click(access.getByRole('button', { name: 'Skip for now' }))
  expect(screen.queryByRole('dialog')).toBeNull()
  expect(sent.map((call) => call.path)).toEqual(['/applications', '/applications/3/targets'])
})

it('offers ends to choose from, with a date field only for a date', async () => {
  answers['/applications'] = shop(target(1, 'shop'))
  draw()
  fireEvent.click(await screen.findByRole('button', { name: /Access: 2/ }))
  await screen.findByRole('option', { name: 'dana' })
  const ends = screen.getByLabelText<HTMLSelectElement>('Ends')
  expect([...ends.options].map((option) => option.text)).toEqual([
    'No end', '1 day', '7 days', '30 days', 'Pick a date',
  ])
  type('Ends', 'date')
  expect(screen.getByLabelText('End date')).toBeTruthy()
  type('Ends', '7')
  expect(screen.queryByLabelText('End date')).toBeNull()

  type('Person', '5')
  const from = Date.now()
  press('Give access')
  await waitFor(() => expect(sent).toHaveLength(1))
  const { expires_at } = sent[0].body as { expires_at: string }
  const days = (Date.parse(expires_at) - from) / 86_400_000
  expect(days).toBeGreaterThanOrEqual(7)
  expect(days).toBeLessThan(7.01)
})

it('says on the card what is missing, with the button for it, and shows no totals', async () => {
  const [entry] = shop(target(1, 'shop')).items
  answers['/applications'] = {
    items: [
      { ...entry, access_count: 0 },
      { ...entry, id: 4, name: 'empty', targets: [], access_count: 0 },
      { ...entry, id: 5, name: 'whole' },
    ],
  }
  draw()
  // One card lacks people; the empty one says only what comes first.
  expect(await screen.findAllByText('Nobody has access yet.')).toHaveLength(1)
  expect(screen.getAllByText('Nothing is included yet.')).toHaveLength(1)
  expect(screen.queryByRole('button', { name: /Access: 0/ })).toBeNull()
  expect(screen.queryByText('With nobody')).toBeNull()

  press('Give access to shop')
  expect(screen.getByRole('dialog', { name: /Access to shop/ })).toBeTruthy()
  fireEvent.click(screen.getAllByRole('button', { name: 'Close' })[0])
  press('Choose what to include in empty')
  expect(screen.getByRole('dialog', { name: /Edit empty/ })).toBeTruthy()
})

it('says which release to add for an object that has one, and saves without it after', async () => {
  const reason =
    'StatefulSet.apps/cache belongs to the Helm release shop; add that release instead'
  refusals['PUT /applications/3/targets'] = refused(409, { error: reason })
  const sheet = await startCreating()
  await find()
  const cache = await sheet.findByLabelText<HTMLInputElement>('cache StatefulSet (apps)')
  fireEvent.click(cache)
  fireEvent.click(sheet.getByRole('button', { name: 'Create application' }))
  expect((await sheet.findByRole('alert')).textContent).toBe(`What you ticked was not saved. ${reason}`)
  // Nothing is lost: the tick, the name and the sheet are there to correct.
  expect(cache.checked).toBe(true)
  expect(sheet.getByLabelText<HTMLInputElement>('Name').value).toBe('cache')
  expect(report).not.toHaveBeenCalled()

  refusals = {}
  fireEvent.click(cache)
  fireEvent.click(sheet.getByLabelText('shop'))
  type('Name', 'Web shop')
  fireEvent.click(sheet.getByRole('button', { name: 'Save' }))
  expect(await screen.findByRole('dialog', { name: /Who can see Web shop\?/ })).toBeTruthy()
  expect(sent.map((call) => call.method)).toEqual(['POST', 'PUT', 'PATCH', 'PUT'])
  expect(sent[3].body).toEqual({
    targets: [{ cluster_id: 7, namespace: 'team', kind: 'helm_release', value: 'shop' }],
  })
})

it('keeps the form and adds nothing when the application itself is refused', async () => {
  refusals['POST /applications'] = refused(409, { error: 'There is already an application named shop.' })
  const sheet = await startCreating()
  fireEvent.click(sheet.getByRole('button', { name: 'Create application' }))
  expect((await sheet.findByRole('alert')).textContent).toBe('Choose a namespace first.')
  await find()
  await sheet.findByLabelText('shop')
  fireEvent.click(sheet.getByRole('button', { name: 'Create application' }))
  expect(sheet.getByText('Tick a release or an object, or add a label.')).toBeTruthy()
  expect(sent).toEqual([])
  fireEvent.click(sheet.getByLabelText('shop'))
  fireEvent.click(sheet.getByRole('button', { name: 'Create application' }))
  expect(await sheet.findByText('There is already an application named shop.')).toBeTruthy()
  expect(sent).toHaveLength(1)
  expect(sheet.getByRole('button', { name: 'Create application' })).toBeTruthy()
})

it('creates once however often it is pressed, and gives access once', async () => {
  const sheet = await startCreating()
  await find()
  fireEvent.click(await sheet.findByLabelText('shop'))
  const form = sheet.getByLabelText('Name').closest('form')!
  fireEvent.submit(form)
  fireEvent.submit(form)
  const access = within(await screen.findByRole('dialog', { name: /Who can see shop\?/ }))
  expect(sent.map((call) => call.method)).toEqual(['POST', 'PUT'])
  await access.findByRole('option', { name: 'dana' })

  const give = access.getByRole('form', { name: 'Give access' })
  fireEvent.submit(give)
  expect(access.getByText('Choose a person.')).toBeTruthy()
  expect(document.activeElement).toBe(access.getByLabelText('Person'))
  type('Ends', 'date')
  type('Person', '5')
  type('End date', '2020-01-01T00:00')
  fireEvent.submit(give)
  expect(access.getByText('Choose an end date in the future.')).toBeTruthy()
  expect(document.activeElement).toBe(access.getByLabelText('End date'))
  expect(sent).toHaveLength(2)

  type('Ends', 'never')
  refusals['POST /applications/3/access'] = refused(400, { error: 'The application has nothing on that cluster.' })
  fireEvent.submit(give)
  expect(await access.findByText('The application has nothing on that cluster.')).toBeTruthy()
  expect(access.getByLabelText<HTMLSelectElement>('Person').value).toBe('5')
  refusals = {}
  fireEvent.submit(give)
  fireEvent.submit(give)
  // A disabled button would drop the keyboard's place.
  expect(access.getByRole<HTMLButtonElement>('button', { name: 'Saving…' }).disabled).toBe(false)
  await waitFor(() => expect(report).toHaveBeenCalledTimes(2))
  expect(sent.slice(3)).toEqual([
    { method: 'POST', path: '/applications/3/access', body: { cluster_id: 7, user_id: 5, level: 'logs', expires_at: undefined } },
  ])
})

it('adds a label only after showing what it matches and who can change that', async () => {
  const sheet = await startCreating()
  await find(
    candidates({
      matches: [
        { kind: 'Deployment', group: 'apps', name: 'web', namespace: 'team', application: null },
        { kind: 'Pod', group: '', name: 'both', namespace: 'team', application: { id: 4, name: 'Payments' } },
      ],
    }),
  )
  await sheet.findByLabelText('Label')
  expect(sheet.queryByRole('button', { name: 'Add this label' })).toBeNull()
  type('Label', ' app=shop ')
  fireEvent.keyDown(sheet.getByLabelText('Label'), { key: 'Enter' })

  const matches = await sheet.findByRole('list', { name: 'Objects with app=shop' })
  expect(matches.textContent).toContain('web Deployment (apps)')
  expect(matches.textContent).toContain('both Not included: also in Payments')
  expect(sheet.getByText(/Anyone who can edit labels in team can change who sees what/)).toBeTruthy()
  expect(looks().at(-1)?.[1]).toEqual({
    params: { namespace: 'team', label: 'app=shop', application: undefined },
  })
  expect(sent).toEqual([])

  press('Add this label')
  expect(sheet.getByRole('region', { name: 'In this application' }).textContent).toContain('app=shop')
  // Typing another one takes the answer about the first away.
  type('Label', 'app=pay')
  expect(sheet.queryByRole('list', { name: 'Objects with app=shop' })).toBeNull()

  type('Name', 'shop')
  fireEvent.click(sheet.getByRole('button', { name: 'Create application' }))
  await waitFor(() => expect(sent).toHaveLength(2))
  expect(sent[1].body).toEqual({
    targets: [{ cluster_id: 7, namespace: 'team', kind: 'label', value: 'app=shop' }],
  })
})
