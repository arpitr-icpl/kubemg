/**
 * @vitest-environment jsdom
 */
import type { ReactNode } from 'react'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { AccessScope, Cluster } from '../api/types'
import { invalidateQueries } from '../lib/query'
import { discoverCategories } from '../lib/resources'
import { Explore } from './Explore'

/*
 * What Explore offers to write follows the role in the namespace on screen: a
 * list across namespaces offers a new object only for those that take one.
 */

let scopes: AccessScope[] = []
const secrets = vi.hoisted(() => ({ answer: {} as Record<string, unknown> }))

vi.mock('axios', async (original) => {
  const actual = await original<typeof import('axios')>()
  const create = (config?: object) => {
    const http = actual.default.create(config)
    http.defaults.adapter = async (request) => ({
      data: secrets.answer,
      status: 200,
      statusText: 'OK',
      headers: {},
      config: request,
    })
    return http
  }
  return { ...actual, default: { ...actual.default, create } }
})
vi.mock('../api/client', async (original) => {
  const actual = await original<typeof import('../api/client')>()
  return {
    ...Object.fromEntries(
      Object.entries(actual).map(([name, value]) => [
        name,
        name.startsWith('fetch') ? () => new Promise(() => {}) : value,
      ]),
    ),
    fetchNamespaces: async () => ({
      namespaces: ['a', 'b'].map((name) => ({ name, status: 'Active', created_at: '' })),
      scoped: false,
    }),
    fetchConfigMaps: async () => [],
    fetchSecrets: actual.fetchSecrets,
    fetchCustomResources: async () => ({ items: [], available: true }),
  }
})
vi.mock('../components/AppShell', () => ({
  AppShell: ({ children, scope }: { children: ReactNode; scope?: ReactNode }) => (
    <main>
      {scope}
      {children}
    </main>
  ),
}))
vi.mock('../state/auth-context', () => ({ useAuth: () => ({ user: { role: 'user' } }) }))
vi.mock('../state/result-context', () => ({ useResult: () => () => {} }))
vi.mock('../state/confirm-context', () => ({ useConfirm: () => async () => true }))
const inventory = vi.hoisted(() => ({ discovered: [] as unknown[] }))
vi.mock('../state/inventory-context', () => ({
  useInventory: () => ({ ...inventory, categories: [], ready: true }),
}))
const fleet = vi.hoisted(() => ({ clusters: [] as unknown[] }))
vi.mock('../state/clusters-context', () => ({
  useClusters: () => ({ clusters: fleet.clusters, loading: false }),
}))

function open(resource: string, namespace: string) {
  fleet.clusters = [
    {
      id: 7,
      name: 'prod',
      connection_mode: 'agent',
      agent_attached: true,
      k8s_role: 'view',
      namespaces: [],
      scopes,
    } as unknown as Cluster,
  ]
  render(
    <MemoryRouter initialEntries={[`/clusters/7/explore/${resource}?ns=${namespace}`]}>
      <Routes>
        <Route path="/clusters/:id/explore/*" element={<Explore />} />
      </Routes>
    </MemoryRouter>,
  )
}

beforeEach(() => {
  invalidateQueries()
  scopes = [
    { role: 'view', namespaces: [], source: 'local' },
    { role: 'edit', namespaces: ['b'], source: 'local' },
  ]
})
afterEach(cleanup)

it('offers nothing to create where the role only reads', async () => {
  open('configmaps', 'a')
  expect(await screen.findByText('No configmaps')).toBeTruthy()
  expect(screen.queryByRole('button', { name: /^Create/ })).toBeNull()
  expect(screen.queryByRole('button', { name: 'From template' })).toBeNull()
})

it('creates from every namespace only into the ones that take it', async () => {
  open('configmaps', '*')
  await screen.findByRole('option', { name: 'b' })
  fireEvent.click(await screen.findByRole('button', { name: /^Create/ }))
  const picker = within(screen.getByRole('dialog')).getByLabelText<HTMLSelectElement>('Namespace')
  expect([...picker.options].map((option) => option.value)).toEqual(['b'])
})

describe('a list the cluster refused in part', () => {
  it('names what was left out, with the reason, and never reads as none', async () => {
    secrets.answer = { secrets: [], incomplete: true, unreadable_namespaces: ['b'], reason: 'view may not list secrets' }
    open('secrets', '*')
    expect(await screen.findByText('Secrets in b could not be read.')).toBeTruthy()
    expect(screen.getByText('view may not list secrets')).toBeTruthy()
    expect(screen.getByText('No secrets in the namespaces that could be read')).toBeTruthy()
    expect(screen.getByText('0 - partial')).toBeTruthy()
  })

  it('still says so when the names are not known', async () => {
    secrets.answer = { secrets: [], incomplete: true, unreadable_namespaces: [] }
    open('secrets', '*')
    expect(await screen.findByText('Secrets in some namespaces could not be read.')).toBeTruthy()
  })

  it('says nothing over a complete answer', async () => {
    secrets.answer = { secrets: [] }
    open('secrets', '*')
    expect(await screen.findByText('No secrets')).toBeTruthy()
    expect(screen.queryByText(/could not be read/)).toBeNull()
  })
})

it.each([
  ['the cluster', [], 1],
  ['a namespace', ['b'], 0],
])('creates a GatewayClass with edit on %s', async (_, namespaces, offered) => {
  inventory.discovered = discoverCategories([
    {
      group: 'gateway.networking.k8s.io',
      kind: 'GatewayClass',
      plural: 'gatewayclasses',
      scope: 'Cluster',
      versions: ['v1'],
    },
  ])
  scopes = [{ role: 'edit', namespaces, source: 'local' }]
  open('crd:gateway.networking.k8s.io/v1/gatewayclasses', '*')
  expect(await screen.findByRole('heading', { name: 'GatewayClasses' })).toBeTruthy()
  await screen.findByText('No gatewayclasses')
  expect(screen.queryAllByRole('button', { name: 'Create GatewayClass' })).toHaveLength(offered)
})
