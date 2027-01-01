/**
 * @vitest-environment jsdom
 */
import type { ReactNode } from 'react'
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, expect, it, vi } from 'vitest'

import type { Permission } from '../api/types'
import { PermissionsMatrix } from './PermissionsMatrix'

/*
 * Grants on one cluster are not joined, so the cell says each one with its own
 * namespaces, and a click edits the one an administrator wrote.
 */

const grant = (over: Partial<Permission>): Permission => ({
  subject_type: 'user',
  subject_id: 4,
  subject_name: 'alice',
  cluster_id: 7,
  cluster_name: 'prod',
  k8s_role: 'view',
  namespaces: [],
  source: 'local',
  ...over,
})

vi.mock('../api/client', () => ({
  fetchPermissions: async () => ({
    user_permissions: [
      grant({ k8s_role: 'edit', namespaces: ['a'] }),
      grant({ source: 'sso' }),
      grant({ source: 'jit', k8s_role: 'cluster-admin', namespaces: ['b'] }),
    ],
    group_permissions: [],
  }),
  fetchUsers: async () => [{ id: 4, username: 'alice', system_role: 'user', is_active: true }],
  fetchGroups: async () => [],
  fetchMergeImpact: async () => ({ rows: [], total: 0 }),
  assignPermission: vi.fn(),
  revokePermission: vi.fn(),
  errorMessage: (_err: unknown, fallback: string) => fallback,
}))
vi.mock('../components/AppShell', () => ({
  AppShell: ({ children }: { children: ReactNode }) => <main>{children}</main>,
}))
vi.mock('../state/auth-context', () => ({ useAuth: () => ({ user: { role: 'admin' } }) }))
vi.mock('../state/confirm-context', () => ({ useConfirm: () => async () => true }))
vi.mock('../state/clusters-context', () => ({
  useClusters: () => ({
    clusters: [{ id: 7, name: 'prod', environment: 'production', connection_mode: 'agent' }],
  }),
}))

afterEach(cleanup)

it('lists every grant in the cell and edits the one written by hand', async () => {
  render(
    <MemoryRouter>
      <PermissionsMatrix />
    </MemoryRouter>,
  )
  const cell = await screen.findByTitle("Edit alice's access to prod")
  expect(cell.textContent).toBe('edita' + 'viewall namespaces' + '+cluster-admin · b')

  fireEvent.click(cell)
  const sheet = within(screen.getByRole('dialog'))
  expect(sheet.getByLabelText<HTMLSelectElement>('Kubernetes role').value).toBe('edit')
  expect(sheet.getByLabelText<HTMLInputElement>('Namespaces').value).toBe('a')
})
