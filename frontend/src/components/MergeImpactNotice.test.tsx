/**
 * @vitest-environment jsdom
 */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import type { MergeImpactRow } from '../api/types'
import { invalidateQueries } from '../lib/query'
import { MergeImpactNotice } from './MergeImpactNotice'

/*
 * An administrator is told who reaches less, and told nothing when nobody does.
 * A check that failed is not the same as a list that came back empty.
 */

let role = 'admin'
let rows: MergeImpactRow[] = []
let refuse: string | null = null
const asked: Array<{ limit: number; offset: number }> = []

vi.mock('../state/auth-context', () => ({ useAuth: () => ({ user: { role } }) }))
vi.mock('../api/client', () => ({
  fetchMergeImpact: async (page: { limit: number; offset: number }) => {
    asked.push(page)
    if (refuse) throw new Error(refuse)
    return { rows: rows.slice(page.offset, page.offset + page.limit), total: rows.length }
  },
  errorMessage: (err: unknown) => (err as Error).message,
}))

const row = (over: Partial<MergeImpactRow> = {}): MergeImpactRow => ({
  user_id: 4,
  username: 'alice',
  cluster_id: 7,
  cluster: 'prod',
  namespace: '',
  role_before: 'edit',
  role_after: 'view',
  ...over,
})
const show = () =>
  render(
    <MemoryRouter>
      <MergeImpactNotice />
    </MemoryRouter>,
  )

beforeEach(() => {
  role = 'admin'
  rows = []
  refuse = null
  asked.length = 0
  invalidateQueries()
})
afterEach(cleanup)

it('names each person, the place, and the role before and after', async () => {
  rows = [row(), row({ user_id: 5, username: 'bob', namespace: 'b', role_after: '' })]
  show()
  fireEvent.click(await screen.findByRole('button', { name: 'Show who' }))

  expect(screen.getByRole('link', { name: 'alice' }).getAttribute('href')).toBe('/admin/users/4')
  const items = screen.getAllByRole('listitem').map((item) => item.textContent)
  expect(items[0]).toContain('every other namespace: was edit, now view')
  expect(items[1]).toContain('b: was edit, now no access')
})

it('draws nothing when nobody is affected', async () => {
  const { container } = show()
  await waitFor(() => expect(asked).toHaveLength(1))
  expect(container.textContent).toBe('')
})

it('says the check failed, with the reason', async () => {
  refuse = 'could not load cluster access'
  show()
  expect(await screen.findByText(/could not load cluster access/)).toBeTruthy()
})

it('is not asked for by somebody who is not an administrator', () => {
  role = 'user'
  show()
  expect(asked).toHaveLength(0)
})

it('reads the rest of a long list on request', async () => {
  rows = Array.from({ length: 60 }, (_, i) => row({ user_id: i, username: `user-${i}` }))
  show()
  fireEvent.click(await screen.findByRole('button', { name: 'Show who' }))
  expect(screen.getAllByRole('listitem')).toHaveLength(50)

  fireEvent.click(screen.getByRole('button', { name: 'Show more' }))
  await waitFor(() => expect(screen.getAllByRole('listitem')).toHaveLength(60))
  expect(asked[1]).toEqual({ limit: 50, offset: 50 })
  expect(screen.queryByRole('button', { name: 'Show more' })).toBeNull()
})
