/**
 * @vitest-environment jsdom
 */
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { Link, MemoryRouter, Route, Routes } from 'react-router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import type { Cluster } from '../api/types'
import { exploreCategories } from '../lib/resources'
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

const version = vi.fn(async () => ({ version: '1.2.3', docs_url: 'https://docs.test/' }))

vi.mock('../api/client', () => ({
  fetchServerVersion: () => version(),
  errorMessage: (_err: unknown, fallback: string) => fallback,
}))
vi.mock('../lib/useVulnCounts', () => ({ useVulnCounts: () => new Map() }))
vi.mock('../pages/registry', () => ({ preloadPages: () => () => {} }))
vi.mock('../state/auth-context', () => ({
  useAuth: () => ({ user: { id: 1, username: 'ada', role: 'admin' }, signOut: () => {} }),
}))
vi.mock('../state/clusters-context', () => ({ useClusters: () => ({ clusters: [cluster] }) }))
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
  version.mockClear()
  scrollTo.mockClear()
  vi.stubGlobal('scrollTo', scrollTo)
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
  vi.unstubAllGlobals()
})

function draw() {
  return render(
    <MemoryRouter initialEntries={['/clusters/1/pods']}>
      <Deck>
        <Routes>
          <Route path="/clusters/1/pods" element={<h1>Pods page</h1>} />
          <Route path="/clusters/1/services" element={<Link to="/clusters/1/pods">back</Link>} />
          <Route path="*" element={<h1>Elsewhere</h1>} />
        </Routes>
      </Deck>
    </MemoryRouter>,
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
