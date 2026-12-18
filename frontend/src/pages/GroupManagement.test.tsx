/**
 * @vitest-environment jsdom
 */
import type { ReactNode } from 'react'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import type { Group } from '../api/types'
import { GroupManagement } from './GroupManagement'

/*
 * A group's Kubernetes name is what Role bindings in the clusters are bound to,
 * so what is asserted is when it can be edited: until a cluster confirms it.
 */

let groups: Group[] = []
const renames: Array<{ id: number; name: string }> = []

vi.mock('../api/client', () => ({
  fetchGroups: async () => groups,
  fetchUsers: async () => [],
  addGroupMember: vi.fn(),
  removeGroupMember: vi.fn(),
  createGroup: vi.fn(),
  deleteGroup: vi.fn(),
  updateGroupK8sName: async (id: number, name: string) => {
    renames.push({ id, name })
    return groups[0]
  },
  errorMessage: (_err: unknown, fallback: string) => fallback,
}))
vi.mock('../components/AppShell', () => ({
  AppShell: ({ children, actions }: { children: ReactNode; actions?: ReactNode }) => (
    <main>
      {actions}
      {children}
    </main>
  ),
}))
vi.mock('../state/confirm-context', () => ({ useConfirm: () => async () => true }))
vi.mock('../state/result-context', () => ({ useResult: () => () => {} }))

function group(over: Partial<Group>): Group {
  return {
    id: 4,
    name: 'Payments',
    member_ids: [],
    created_at: new Date().toISOString(),
    k8s_name: 'payments',
    k8s_name_locked: false,
    team_group: 'kubemg:g:payments',
    ...over,
  }
}

beforeEach(() => {
  renames.length = 0
})
afterEach(cleanup)

it('lets a name be changed until a cluster confirms it', async () => {
  groups = [group({})]
  render(<GroupManagement />)

  const input = await screen.findByLabelText('Kubernetes name')
  const save = screen.getByRole('button', { name: 'Save' }) as HTMLButtonElement
  expect(screen.getByText('kubemg:g:payments')).toBeTruthy()
  expect(save.disabled).toBe(true)

  fireEvent.change(input, { target: { value: 'Not Valid' } })
  expect(save.disabled).toBe(true)
  fireEvent.change(input, { target: { value: '' } })
  expect(save.disabled).toBe(true)

  fireEvent.change(input, { target: { value: 'pay-core' } })
  fireEvent.click(save)
  await waitFor(() => expect(renames).toEqual([{ id: 4, name: 'pay-core' }]))
})

it('shows a confirmed name without a way to change it', async () => {
  groups = [group({ k8s_name_locked: true })]
  render(<GroupManagement />)

  expect(await screen.findByText('kubemg:g:payments')).toBeTruthy()
  expect(screen.queryByRole('textbox')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Save' })).toBeNull()
})

it('says a group without a name is not seen by clusters', async () => {
  groups = [group({ k8s_name: '', team_group: '' })]
  render(<GroupManagement />)

  expect(await screen.findByText('Not set, so clusters do not see this group.')).toBeTruthy()
})
