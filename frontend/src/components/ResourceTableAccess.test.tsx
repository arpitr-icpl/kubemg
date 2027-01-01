/**
 * @vitest-environment jsdom
 */
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router'
import { afterEach, expect, it, vi } from 'vitest'

import type { Cluster, ClusterNode, HelmRelease, Workload } from '../api/types'
import { mayWrite } from '../lib/access'
import { ResourceView } from './ResourceTables'
import type { LoadedResource, RowSelection } from './ResourceTables'

/*
 * A list across namespaces can hold rows the person may change beside rows they
 * may only read, so each row's own namespace decides what it offers.
 */

afterEach(cleanup)

const cluster = {
  k8s_role: 'view',
  namespaces: [],
  scopes: [
    { role: 'view', namespaces: [], source: 'local' },
    { role: 'edit', namespaces: ['a'], source: 'jit' },
  ],
} as unknown as Cluster
const writable = (namespace?: string) => mayWrite(cluster, namespace)

const selection: RowSelection = { has: () => false, toggle: vi.fn(), setMany: vi.fn() }

function show(loaded: LoadedResource) {
  render(
    <MemoryRouter>
      <ResourceView
        loaded={loaded}
        showNamespace
        mayWrite={writable}
        selection={selection}
        onSelectPod={() => {}}
        onManifest={() => {}}
        onAction={() => {}}
        onDelete={() => {}}
        onCordon={() => {}}
        onValues={() => {}}
        onUninstall={() => {}}
      />
    </MemoryRouter>,
  )
}

const workload = (namespace: string): Workload => ({
  kind: 'Deployment',
  name: `api-${namespace}`,
  namespace,
  ready: 1,
  desired: 1,
  images: [],
  created_at: '2026-01-01T00:00:00Z',
})

function menuOf(name: string): string[] {
  fireEvent.click(screen.getByRole('button', { name: `Actions for ${name}` }))
  const items = screen.getAllByRole('menuitem').map((item) => item.textContent ?? '')
  fireEvent.keyDown(document, { key: 'Escape' })
  return items
}

it("offers a row's changes by that row's own namespace", () => {
  show({ kind: 'workloads', rows: [workload('a'), workload('b')] })

  expect(screen.getByRole('button', { name: 'Scale api-a' })).toBeTruthy()
  expect(screen.getByRole('button', { name: 'Restart api-a' })).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Scale api-b' })).toBeNull()
  expect(screen.queryByRole('button', { name: 'Restart api-b' })).toBeNull()
  expect(menuOf('api-a')).toEqual(['View details', 'View as YAML', 'Edit', 'Delete'])
})

it('still opens a row that can only be read', () => {
  show({ kind: 'workloads', rows: [workload('b')] })
  expect(menuOf('api-b')).toEqual(['View details', 'View as YAML'])
})

it('ticks only the rows that can be changed, select-all included', () => {
  show({ kind: 'workloads', rows: [workload('a'), workload('b')] })

  expect(screen.getByRole('checkbox', { name: 'Select api-a' })).toBeTruthy()
  expect(screen.queryByRole('checkbox', { name: 'Select api-b' })).toBeNull()

  fireEvent.click(screen.getByRole('checkbox', { name: 'Select every row shown' }))
  const rows = vi.mocked(selection.setMany).mock.calls[0][0]
  expect(rows.map((row) => row.name)).toEqual(['api-a'])
})

it('does not offer Cordon for a role held in a namespace', () => {
  const node = { name: 'node-1', ready: true, roles: [], version: 'v1', created_at: '' }
  show({ kind: 'nodes', rows: [node as unknown as ClusterNode] })
  expect(menuOf('node-1')).toEqual(['View details', 'View as YAML'])
})

it('offers a release its values to read, and to change only where that is held', () => {
  const release = (namespace: string) =>
    ({ name: `shop-${namespace}`, namespace, revision: 1, status: 'deployed' }) as HelmRelease
  show({ kind: 'helmreleases', rows: [release('a'), release('b')] })

  expect(screen.getByRole('button', { name: 'Uninstall shop-a' })).toBeTruthy()
  expect(screen.getByRole('button', { name: 'Edit the values of shop-a' })).toBeTruthy()
  expect(screen.getByRole('button', { name: 'View the values of shop-b' })).toBeTruthy()
  expect(screen.queryByRole('button', { name: 'Edit the values of shop-b' })).toBeNull()
  expect(screen.queryByRole('button', { name: 'Uninstall shop-b' })).toBeNull()
})
