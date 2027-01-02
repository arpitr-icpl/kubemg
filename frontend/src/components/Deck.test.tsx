/**
 * @vitest-environment jsdom
 */
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { Link, MemoryRouter, Route, Routes } from 'react-router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import type { Cluster, ReadOnlyMode } from '../api/types'
import { exploreCategories } from '../lib/resources'
import { ResultContext } from '../state/result-context'
import { Deck } from './Deck'

/*
 * The deck is mounted once and only the page inside it changes. What is asserted
 * is that the sidebar a reader clicked in is the very same one afterwards.
 */

const cluster = {
  id: 1,
  name: 'prod-eu',
  environment: 'prod',
  connection_mode: 'agent',
  agent_attached: true,
  status: 'connected',
} as unknown as Cluster

/** A fleet of `count`, registered in order: cluster-1, cluster-2, … */
const fleetOf = (count: number) =>
  Array.from({ length: count }, (_, index) => ({
    ...cluster,
    id: index + 1,
    name: `cluster-${index + 1}`,
  })) as Cluster[]

const version = vi.fn(async () => ({ version: '1.2.3', docs_url: 'https://docs.test/' }))

const session = vi.hoisted(() => ({
  readOnly: undefined as ReadOnlyMode | undefined,
  /** Laid over the administrator the deck is drawn for. */
  account: {} as object,
  role: 'admin',
  clusters: undefined as Cluster[] | undefined,
}))

vi.mock('../api/client', () => ({
  fetchMFA: async () => ({ applies: true, enrolled: false, required: false, factors: [], recovery_codes_remaining: 0 }),
  fetchServerVersion: () => version(),
  errorMessage: (_err: unknown, fallback: string) => fallback,
}))
vi.mock('../lib/useVulnCounts', () => ({ useVulnCounts: () => new Map() }))
vi.mock('../pages/registry', () => ({ preloadPages: () => () => {} }))
vi.mock('../state/auth-context', () => ({
  useAuth: () => ({
    user: { id: 1, username: 'ada', role: session.role, read_only: session.readOnly, ...session.account },
    signOut: () => {},
    replaceUser: () => {},
  }),
}))
vi.mock('../state/clusters-context', () => ({ useClusters: () => ({ clusters: session.clusters ?? [cluster], reload: async () => {} }) }))
vi.mock('../state/inventory-context', () => ({
  useInventory: () => ({ categories: exploreCategories([]) }),
}))
vi.mock('../state/shell-dock-context', () => ({
  useShellDock: () => ({ open: false, toggle: () => {} }),
}))
vi.mock('../state/branding-context', () => ({
  useBranding: () => ({ branding: null, loaded: true }),
}))

const scrollTo = vi.fn()

beforeEach(() => {
  session.role = 'admin'
  session.clusters = [cluster]
  localStorage.clear()
  version.mockClear()
  scrollTo.mockClear()
  vi.stubGlobal('scrollTo', scrollTo)
  // jsdom has no layout to scroll; the cluster menu asks for it on opening.
  Element.prototype.scrollIntoView = () => {}
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
  vi.stubGlobal(
    'ResizeObserver',
    class {
      observe() {}
      disconnect() {}
    },
  )
})
afterEach(() => {
  cleanup()
  session.readOnly = undefined
  session.account = {}
  session.clusters = undefined
  vi.unstubAllGlobals()
})

function draw(at = '/clusters/1/pods') {
  return render(
    <ResultContext.Provider value={() => {}}>
      <MemoryRouter initialEntries={[at]}>
        <Deck>
          <Routes>
            <Route path="/clusters/1/pods" element={<h1>Pods page</h1>} />
            <Route path="/clusters/1/services" element={<Link to="/clusters/1/pods">back</Link>} />
            <Route path="/clusters/10/pods" element={<h1>Pods on the tenth</h1>} />
            <Route path="*" element={<h1>Elsewhere</h1>} />
          </Routes>
        </Deck>
      </MemoryRouter>
    </ResultContext.Provider>,
  )
}

const tree = () => document.querySelector('aside') as HTMLElement
const row = (name: string) =>
  [...tree().querySelectorAll('a')].find((link) => link.textContent?.trim() === name) as HTMLElement

it('keeps its sidebar and footer from page to page', async () => {
  draw()
  await screen.findByText('1.2.3')
  const before = { tree: tree(), footer: document.querySelector('footer') }
  expect(row('Pods').getAttribute('aria-current')).toBe('page')

  fireEvent.click(row('Services'))

  expect(screen.queryByText('Pods page')).toBeNull()
  expect(row('Services').getAttribute('aria-current')).toBe('page')
  expect(tree()).toBe(before.tree)
  expect(document.querySelector('footer')).toBe(before.footer)
  expect(version).toHaveBeenCalledTimes(1)
})

it('starts a new page at its top', () => {
  draw()
  expect(scrollTo).not.toHaveBeenCalled()
  fireEvent.click(row('Services'))
  expect(scrollTo).toHaveBeenCalledWith(0, 0)
})

it('spends the tree filter on the row it found', () => {
  draw()
  const filter = () => tree().querySelector('input') as HTMLInputElement
  fireEvent.change(filter(), { target: { value: 'serv' } })
  expect(row('Pods')).toBeUndefined()

  fireEvent.click(row('Services'))
  expect(filter().value).toBe('')
  expect(row('Pods')).toBeTruthy()
})

it('says read-only mode is on from every page, and opens the way to end it', async () => {
  draw()
  expect(screen.queryByText(/^Read-only until/)).toBeNull()
  cleanup()

  const end = new Date()
  end.setDate(end.getDate() + 1)
  end.setHours(18, 0, 0, 0)
  session.readOnly = { scope: 'production', until: end.toISOString() }
  draw()
  fireEvent.click(screen.getByRole('button', { name: 'Read-only until 18:00' }))
  expect(await screen.findByRole('button', { name: 'End now' })).toBeTruthy()
})

it('stops saying so once the end has passed', () => {
  session.readOnly = { scope: 'all', until: new Date(Date.now() - 1000).toISOString() }
  draw()
  expect(screen.queryByText(/^Read-only until/)).toBeNull()
})

/** Every destination the palette offers, by its label. */
function searchable(): string[] {
  fireEvent.click(screen.getByRole('button', { name: /^Search/ }))
  return within(screen.getByRole('listbox', { name: 'Destinations' }))
    .getAllByRole('option')
    .map((option) => option.querySelector('span.block')?.textContent ?? '')
}

it('offers somebody with only applications nothing about clusters', () => {
  session.account = { role: 'user', application_access: true, cluster_access: false }
  session.clusters = []
  draw()
  expect(screen.getAllByRole('link', { name: /applications/i }).length).toBeGreaterThan(0)
  for (const name of [/all clusters/i, 'Fleet overview', 'My access', 'Administration']) {
    expect(screen.queryByRole('link', { name })).toBeNull()
  }
  expect(screen.queryByRole('button', { name: 'Read-only mode' })).toBeNull()
  expect(screen.queryByTitle('Switch cluster')).toBeNull()
  expect(searchable()).toEqual(['My applications', 'My profile', 'My credentials'])

  fireEvent.keyDown(screen.getByRole('dialog', { name: 'Jump to' }), { key: 'Escape' })
  fireEvent.click(screen.getByRole('button', { name: 'Open navigation' }))
  const phone = within(screen.getByRole('dialog', { name: 'Navigation' }))
  expect(phone.getByRole('link', { name: 'My applications' })).toBeTruthy()
  expect(phone.queryByRole('link', { name: 'Fleet overview' })).toBeNull()
  expect(phone.queryByRole('link', { name: 'My access' })).toBeNull()
})

it('adds My applications to the menu of somebody who also holds a cluster', () => {
  session.account = { role: 'user', application_access: true, cluster_access: true }
  draw()
  expect(screen.getByRole('link', { name: 'My applications' })).toBeTruthy()
  expect(screen.getByRole('link', { name: 'My access' })).toBeTruthy()
  expect(searchable()).toEqual(expect.arrayContaining(['All clusters', 'My applications', 'My access']))
})

it('leaves the menu as it was for somebody with no application', () => {
  session.account = { role: 'user', application_access: false, cluster_access: false }
  draw()
  expect(screen.queryByRole('link', { name: 'My applications' })).toBeNull()
  expect(screen.getByRole('link', { name: 'My access' })).toBeTruthy()
})

const rail = () => screen.getByRole('navigation', { name: 'Clusters' })
const chips = () =>
  [...rail().querySelectorAll('a')].map((link) => link.title).filter((title) => title.startsWith('cluster-'))
const more = () => within(rail()).queryByRole('button', { name: /more clusters?$/ })
const register = () => within(rail()).queryByRole('link', { name: 'Register a cluster' })
const menu = () => screen.queryByRole('menu', { name: 'Switch cluster' })

it.each([0, 1, 8])('draws no overflow chip for a fleet of %i', (count) => {
  session.clusters = fleetOf(count)
  draw()
  expect(chips()).toHaveLength(count)
  expect(more()).toBeNull()
})

it.each([
  [9, '+1 more cluster', '1 more cluster'],
  [11, '+3 more clusters', '3 more clusters'],
])('counts what the rail left out of a fleet of %i', (count, name, title) => {
  session.clusters = fleetOf(count)
  draw()
  expect(chips()).toEqual(fleetOf(8).map((entry) => entry.name))
  expect(more()?.textContent).toBe(name)
  expect(more()?.title).toBe(title)
})

it('shows the overflow chip to everybody, and registering only to an admin', () => {
  session.clusters = fleetOf(11)
  draw()
  const plus = register() as HTMLElement
  // Count first, then the plus: the chip belongs to the clusters above it.
  expect(more()!.compareDocumentPosition(plus) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
  expect(plus.className).toContain('border-dashed')
  expect(more()!.className).not.toContain('border-dashed')
  cleanup()

  session.role = 'user'
  draw()
  expect(more()).toBeTruthy()
  expect(register()).toBeNull()
})

it('opens the whole fleet from the overflow chip, and keeps the page on the cluster picked', () => {
  session.clusters = fleetOf(11)
  draw()
  expect(menu()).toBeNull()
  fireEvent.click(more()!)
  // Eleven clusters and the way back to the fleet.
  expect(within(menu()!).getAllByRole('menuitem')).toHaveLength(12)

  fireEvent.click(within(menu()!).getByRole('menuitem', { name: /cluster-10/ }))
  expect(screen.getByText('Pods on the tenth')).toBeTruthy()
  expect(menu()).toBeNull()
})

it('opens the switcher with the tree hidden and inside Administration', () => {
  session.clusters = fleetOf(11)
  draw()
  fireEvent.click(screen.getByRole('button', { name: 'Hide the tree' }))
  expect(tree()).toBeNull()
  fireEvent.click(more()!)
  expect(menu()).toBeTruthy()
  cleanup()

  draw('/admin/users')
  fireEvent.click(more()!)
  expect(menu()).toBeTruthy()
})

it('closes the overflow switcher on Escape and on a click outside it', () => {
  session.clusters = fleetOf(11)
  draw()
  fireEvent.click(more()!)
  fireEvent.keyDown(screen.getByRole('textbox', { name: 'Filter clusters' }), { key: 'Escape' })
  expect(menu()).toBeNull()

  fireEvent.click(more()!)
  fireEvent.mouseDown(menu()!)
  expect(menu()).toBeTruthy()
  fireEvent.mouseDown(document.body)
  expect(menu()).toBeNull()
})

it('draws no overflow chip, and no cluster rail, for somebody with only applications', () => {
  session.account = { role: 'user', application_access: true, cluster_access: false }
  session.clusters = []
  draw('/me/applications')
  const home = within(screen.getByRole('navigation', { name: 'Home' }))
  expect(home.queryByRole('button', { name: /more clusters?$/ })).toBeNull()
  expect(home.queryByRole('link', { name: 'Register a cluster' })).toBeNull()
  // Nothing but the mark is left on the rail.
  expect(home.getAllByRole('link')).toHaveLength(1)
  expect(screen.queryByRole('navigation', { name: 'Clusters' })).toBeNull()
})

it('counts only clusters for somebody who holds applications as well', () => {
  session.account = { role: 'user', application_access: true, cluster_access: true }
  session.clusters = fleetOf(8)
  draw()
  expect(more()).toBeNull()
  cleanup()

  session.clusters = fleetOf(10)
  draw()
  expect(more()?.title).toBe('2 more clusters')
})
