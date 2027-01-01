/**
 * @vitest-environment jsdom
 */
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import App from './App'

/*
 * Where somebody lands is decided by what the server says they hold, so it is
 * asserted through the real routes. What a page draws is that page's own test.
 */

const me = vi.hoisted(() => ({ holds: {} as object }))

vi.mock('./api/client', async (original) => {
  const actual = await original<typeof import('./api/client')>()
  return {
    ...Object.fromEntries(
      Object.entries(actual).map(([name, value]) => [
        name,
        name.startsWith('fetch') ? () => new Promise(() => {}) : value,
      ]),
    ),
    readToken: () => 'token',
    fetchSetupState: async () => ({ required: false }),
    fetchMe: async () => ({ id: 1, username: 'dana', role: 'user', system_role: 'user', ...me.holds }),
  }
})
vi.mock('./components/Deck', () => ({ Deck: ({ children }: { children: unknown }) => children }))
vi.mock('./components/ShellDock', () => ({ ShellDock: () => null }))

beforeEach(() => {
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }))
  window.history.replaceState(null, '', '/')
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

it('opens on My applications for somebody who holds nothing else', async () => {
  me.holds = { application_access: true, cluster_access: false }
  render(<App />)
  expect(await screen.findByRole('heading', { name: 'My applications' }, { timeout: 15_000 })).toBeTruthy()
  expect(window.location.pathname).toBe('/me/applications')
}, 20_000)

it.each([
  ['a cluster as well', { application_access: true, cluster_access: true }],
  ['nothing', { application_access: false, cluster_access: false }],
  ['what the server did not say', {}],
])('keeps the fleet as the home of somebody who holds %s', async (_what, holds) => {
  me.holds = holds
  render(<App />)
  await waitFor(() => expect(screen.getByRole('heading', { name: 'Fleet' })).toBeTruthy(), {
    timeout: 15_000,
  })
  expect(window.location.pathname).toBe('/')
}, 20_000)
