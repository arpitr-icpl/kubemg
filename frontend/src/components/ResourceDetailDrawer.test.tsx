/**
 * @vitest-environment jsdom
 */
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, expect, it, vi } from 'vitest'

import type { Cluster } from '../api/types'
import { ConfirmProvider } from '../state/ConfirmProvider'
import { ResourceDetailDrawer } from './ResourceDetailDrawer'

// Nothing answers: what is asserted is the frame, not a reading.
vi.mock('../api/client', async (original) => {
  const actual = await original<typeof import('../api/client')>()
  return Object.fromEntries(
    Object.entries(actual).map(([name, value]) => [
      name,
      name.startsWith('fetch') ? () => new Promise(() => {}) : value,
    ]),
  )
})

afterEach(cleanup)

const on = (id: number) => ({ id, name: `cluster-${id}`, connection_mode: 'agent' }) as Cluster

it('closes when the cluster changes under it, so nothing is written to the next one', async () => {
  const onClose = vi.fn()
  const drawer = (cluster: Cluster) => (
    <MemoryRouter>
      <ConfirmProvider>
        <ResourceDetailDrawer
          cluster={cluster}
          target={{ kind: 'deployments', label: 'Deployment', name: 'api', namespace: 'shop' }}
          onClose={onClose}
        />
      </ConfirmProvider>
    </MemoryRouter>
  )
  const { rerender } = render(drawer(on(1)))
  expect(screen.getByRole('dialog')).toBeTruthy()

  rerender(drawer(on(2)))
  expect(screen.queryByRole('dialog')).toBeNull()
  await waitFor(() => expect(onClose).toHaveBeenCalled())
})

it('offers the changes a role allows in the namespace of the object, and only there', () => {
  const cluster = {
    ...on(1),
    k8s_role: 'view',
    namespaces: [] as string[],
    scopes: [
      { role: 'view', namespaces: [] as string[], source: 'local' },
      { role: 'edit', namespaces: ['shop'], source: 'local' },
    ],
  }
  const drawer = (namespace: string) => (
    <MemoryRouter>
      <ConfirmProvider>
        <ResourceDetailDrawer
          key={namespace}
          cluster={cluster}
          target={{ kind: 'deployments', label: 'Deployment', name: 'api', namespace }}
          onClose={() => {}}
        />
      </ConfirmProvider>
    </MemoryRouter>
  )
  const { rerender } = render(drawer('shop'))
  expect(screen.getByRole('button', { name: 'Scale' })).toBeTruthy()
  expect(screen.getByRole('button', { name: 'Restart' })).toBeTruthy()

  rerender(drawer('pay'))
  expect(screen.getByRole('dialog')).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Scale' })).toBeNull()
  expect(screen.queryByRole('button', { name: 'Restart' })).toBeNull()
})
