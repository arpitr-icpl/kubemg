import { expect, it, vi } from 'vitest'

import { adminPages, pages, preloadPages, rarePages } from './registry'

/* Drawn before anybody is signed in, so there is no earlier moment to fetch
   them in. */
const EAGER = ['AuthCallback', 'Login', 'PasswordExpired']

const app = Object.values(
  import.meta.glob<string>('../App.tsx', { query: '?raw', import: 'default', eager: true }),
)[0]

it('leaves App importing only what is drawn before a session exists', () => {
  const imported = [...app.matchAll(/from '\.\/pages\/(?:settings\/)?(\w+)'/g)].map((m) => m[1])
  expect(imported.filter((name) => name !== 'registry').sort()).toEqual(EAGER)

  // Each is reached by a route: a page listed here and routed nowhere would be
  // fetched for everybody and drawn for nobody.
  const lazy = [pages, adminPages, rarePages].flatMap((set) => Object.keys(set))
  for (const name of lazy) expect(app).toContain(`<${name} `)
})

it('fetches administration early for administrators only', async () => {
  vi.useFakeTimers()
  const reader = Object.values(pages).map((page) => vi.spyOn(page, 'preload').mockResolvedValue())
  const admin = Object.values(adminPages).map((page) => vi.spyOn(page, 'preload').mockResolvedValue())
  const rare = Object.values(rarePages).map((page) => vi.spyOn(page, 'preload').mockResolvedValue())
  const asked = (spies: typeof reader) => spies.filter((spy) => spy.mock.calls.length > 0).length

  preloadPages(false)
  await vi.advanceTimersByTimeAsync(5000)
  expect(asked(reader)).toBe(reader.length)
  expect(asked(admin)).toBe(0)

  // Cancelled before the open page has settled: nothing more is asked for.
  preloadPages(true)()
  await vi.advanceTimersByTimeAsync(5000)
  expect(asked(admin)).toBe(0)

  preloadPages(true)
  await vi.advanceTimersByTimeAsync(5000)
  expect(asked(admin)).toBe(admin.length)
  expect(asked(rare)).toBe(0)
  vi.useRealTimers()
})
