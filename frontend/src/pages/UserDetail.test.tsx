/**
 * @vitest-environment jsdom
 */
import type { ReactNode } from 'react'
import { cleanup, render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router'
import { afterEach, expect, it, vi } from 'vitest'

import type { UserAccessReview } from '../api/types'
import { UserDetail } from './UserDetail'

const answer = vi.hoisted(() => ({ review: {} as unknown }))

vi.mock('../api/client', async (original) => {
  const actual = await original<typeof import('../api/client')>()
  return {
    ...Object.fromEntries(
      Object.entries(actual).map(([name, value]) => [
        name,
        name.startsWith('fetch') ? () => new Promise(() => {}) : value,
      ]),
    ),
    fetchUserAccess: async () => answer.review,
  }
})
vi.mock('../components/AppShell', () => ({
  AppShell: ({ children }: { children: ReactNode }) => <main>{children}</main>,
}))
vi.mock('../state/auth-context', () => ({ useAuth: () => ({ user: { id: 1, role: 'admin' } }) }))
vi.mock('../state/result-context', () => ({ useResult: () => () => {} }))
vi.mock('../state/confirm-context', () => ({ useConfirm: () => async () => true }))

afterEach(cleanup)

function open(user: object, clusters: object[]) {
  answer.review = {
    user: { id: 5, username: 'sam', role: 'user', system_role: 'user', auth_source: 'local', is_active: true, ...user },
    groups: [],
    clusters,
  } as unknown as UserAccessReview
  render(
    <MemoryRouter initialEntries={['/admin/users/5']}>
      <Routes>
        <Route path="/admin/users/:id" element={<UserDetail />} />
      </Routes>
    </MemoryRouter>,
  )
}

const cluster = (role: string, source: string) => ({
  cluster_id: 7,
  cluster: 'prod',
  environment: 'production',
  k8s_role: role,
  namespaces: [],
  scopes: [{ role, namespaces: [], source }],
  grants: [{ origin: 'direct', source: 'local', k8s_role: 'edit', namespaces: [] }],
})

it('explains a stored role that read-only mode has lowered', async () => {
  open({ read_only: { scope: 'production' } }, [cluster('view', 'local')])
  expect(await screen.findByText('Reaches 1 cluster')).toBeTruthy()
  expect(screen.getByText(/Read-only mode is on for production clusters/)).toBeTruthy()
  expect(screen.getByText('view')).toBeTruthy()
  expect(screen.getByText('edit')).toBeTruthy()
})

it('does not say an administrator without grants reaches nothing', async () => {
  open({ role: 'admin', system_role: 'super_admin' }, [])
  expect(await screen.findByText('Reaches every cluster')).toBeTruthy()
  expect(screen.getByText('No stored grants')).toBeTruthy()
  expect(screen.queryByText('No access')).toBeNull()
})

it('labels access that comes from being an administrator', async () => {
  open({ role: 'admin', system_role: 'super_admin' }, [cluster('cluster-admin', 'admin')])
  expect(await screen.findByText('as an administrator')).toBeTruthy()
  expect(screen.queryByText(/Read-only mode/)).toBeNull()
})

it('keeps the plain wording for everybody else', async () => {
  open({}, [])
  expect(await screen.findByText('Reaches no cluster')).toBeTruthy()
  expect(screen.getByText('No access')).toBeTruthy()
})
