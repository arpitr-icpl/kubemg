/**
 * @vitest-environment jsdom
 */
import type { ReactNode } from 'react'
import { cleanup, render, screen } from '@testing-library/react'
import { MemoryRouter, Route, Routes } from 'react-router'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { Alarm, Cluster, HelmRelease, PostureFinding } from '../api/types'
import { invalidateQueries } from '../lib/query'
import { ClusterAlerts } from '../pages/ClusterAlerts'
import { SecurityPosture } from '../pages/SecurityPosture'
import { HelmHistoryPanel } from './HelmHistoryPanel'
import { HelmValuesPanel } from './HelmValuesPanel'
import { WorkloadHistoryPanel } from './WorkloadHistoryPanel'
import { YamlPanel } from './YamlPanel'

/*
 * Each surface offers its write by the role in the object's own namespace. In
 * this cluster `mine` can be edited, `read` cannot, and `team` can only be read
 * by role but asserts a team group the cluster may have bound to more.
 */
const cluster = {
  id: 7,
  name: 'prod',
  connection_mode: 'agent',
  agent_attached: true,
  k8s_role: 'view',
  namespaces: ['mine', 'read', 'team'],
  scopes: [
    { role: 'edit', namespaces: ['mine'], source: 'local', team_groups: [] },
    { role: 'view', namespaces: ['read'], source: 'local' },
    { role: 'view', namespaces: ['team'], source: 'group', team_groups: ['pay'] },
  ],
} as unknown as Cluster

const release = (namespace: string, revision = 2) =>
  ({ name: 'shop', namespace, revision, status: 'deployed' }) as HelmRelease
const everywhere = ['mine', 'read', 'team']

vi.mock('../api/client', async (original) => {
  const revision = { name: 'r', created_at: '', images: [], change_cause: '' }
  return {
    ...(await original<typeof import('../api/client')>()),
    fetchObservability: async () => ({ sources: [] }),
    fetchAlarms: async () => ({
      available: true,
      items: everywhere.map(
        (namespace) =>
          ({
            namespace,
            name: `alarm-${namespace}`,
            kind: 'deployments',
            target: `api-${namespace}`,
            condition: 'unavailable',
            condition_label: 'Replicas unavailable',
            for: '5m',
            severity: 'warning',
            expr: '',
            created_at: '',
          }) as Alarm,
      ),
    }),
    fetchNamespaces: async () => ({ namespaces: [], scoped: true }),
    fetchClusterPosture: async () => ({
      findings: everywhere.map(
        (namespace) =>
          ({
            rule: 'privileged',
            title: 'Privileged',
            permits: 1,
            kind: 'Deployment',
            name: `api-${namespace}`,
            namespace,
            field: 'f',
            message: 'm',
            pss_covered: false,
            acknowledged: false,
          }) as unknown as PostureFinding,
      ),
    }),
    fetchResourceYaml: async () => ({
      yaml: 'kind: ConfigMap',
      kind: 'ConfigMap',
      api_version: 'v1',
      name: 'app',
      editable: true,
    }),
    fetchHelmValues: async () => ({ release: release('mine'), yaml: 'a: 1' }),
    fetchHelmHistory: async () => ({
      release: release('mine'),
      history: [release('mine'), release('mine', 1)],
    }),
    fetchWorkloadHistory: async () => ({
      revisions: [
        { ...revision, revision: 2, current: true },
        { ...revision, revision: 1, current: false },
      ],
    }),
  }
})
vi.mock('./AppShell', () => ({
  AppShell: ({ children }: { children: ReactNode }) => <main>{children}</main>,
}))
vi.mock('../state/auth-context', () => ({ useAuth: () => ({ user: { role: 'user' } }) }))
vi.mock('../state/confirm-context', () => ({ useConfirm: () => async () => true }))
vi.mock('../state/result-context', () => ({ useResult: () => () => {} }))
vi.mock('../state/clusters-context', () => ({
  useClusters: () => ({ clusters: [cluster], loading: false }),
}))

beforeEach(() => invalidateQueries())
afterEach(cleanup)

const page = (element: ReactNode) =>
  render(
    <MemoryRouter initialEntries={['/clusters/7']}>
      <Routes>
        <Route path="/clusters/:id" element={element} />
      </Routes>
    </MemoryRouter>,
  )
/** Which namespaces' rows carry the button. */
const rowsWith = (name: string) =>
  screen
    .getAllByRole('button', { name })
    .map((button) => everywhere.find((at) => button.closest('li')?.textContent?.includes(`api-${at}`)))

it('changes and deletes an alarm where the role or a team group may', async () => {
  page(<ClusterAlerts />)
  await screen.findAllByRole('button', { name: 'Change alarm' })
  expect(screen.getAllByText(/api-/, { selector: 'a' })).toHaveLength(3)
  expect(rowsWith('Change alarm')).toEqual(['mine', 'team'])
  expect(rowsWith('Delete alarm')).toEqual(['mine', 'team'])
})

it.each([
  ['edit on the cluster', [{ role: 'edit', namespaces: [], source: 'local' }], true],
  ['edit in a namespace', [{ role: 'edit', namespaces: ['mine'], source: 'local' }], false],
  ['view', [{ role: 'view', namespaces: [], source: 'local' }], false],
])('edits a GatewayClass with %s: %s', async (_, scopes, offered) => {
  render(
    <YamlPanel
      cluster={{ ...cluster, scopes }}
      kind="crd:gateway.networking.k8s.io/v1/gatewayclasses"
      name="istio"
    />,
  )
  await screen.findByText('v1')
  expect(screen.queryAllByRole('button', { name: 'Edit config' })).toHaveLength(offered ? 1 : 0)
})

it('acknowledges a finding by role alone, because kubemg decides that one', async () => {
  page(<SecurityPosture />)
  await screen.findByRole('button', { name: 'Acknowledge' })
  expect(screen.getAllByText(/api-/, { selector: 'a' })).toHaveLength(3)
  expect(rowsWith('Acknowledge')).toEqual(['mine'])
})

describe.each([
  ['mine', true],
  ['read', false],
  ['team', true],
])('in %s', (namespace, offered) => {
  const buttons = (name: string) => screen.queryAllByRole('button', { name }).length > 0

  it('edits YAML', async () => {
    render(<YamlPanel cluster={cluster} kind="configmaps" name="app" namespace={namespace} />)
    await screen.findByText('v1')
    expect(buttons('Edit config')).toBe(offered)
  })

  it('opens YAML ready to type only where it can be changed', async () => {
    render(<YamlPanel cluster={cluster} kind="configmaps" name="app" namespace={namespace} editing />)
    await screen.findByText('v1')
    expect(buttons('Apply to cluster')).toBe(offered)
  })

  it('edits Helm values and upgrades the chart', async () => {
    render(<HelmValuesPanel cluster={cluster} release={release(namespace)} />)
    await screen.findByRole('button', { name: 'Copy' })
    expect(buttons('Edit values')).toBe(offered)
    expect(buttons('Upgrade chart')).toBe(offered)
  })

  it('rolls a release back', async () => {
    render(<HelmHistoryPanel cluster={cluster} release={release(namespace)} />)
    await screen.findByText('current')
    expect(buttons('Roll back to revision 1')).toBe(offered)
  })

  it('rolls a workload back', async () => {
    render(
      <WorkloadHistoryPanel
        cluster={cluster}
        kind="deployments"
        name="api"
        namespace={namespace}
        label="Deployment"
      />,
    )
    await screen.findByText('current')
    expect(buttons('Roll back to revision 1')).toBe(offered)
  })
})
