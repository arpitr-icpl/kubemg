/**
 * @vitest-environment jsdom
 */
import { AxiosError, AxiosHeaders } from 'axios'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import type { Cluster, HelmRelease } from '../api/types'
import { HelmHistoryPanel } from './HelmHistoryPanel'
import { HelmInstallSheet } from './HelmInstallSheet'
import { HelmUninstallSheet } from './HelmUninstallSheet'
import { HelmValuesPanel } from './HelmValuesPanel'

/*
 * A 403 before anything ran is the server's own sentence, drawn once as a
 * refusal. No report of objects or revisions may stand beside it.
 */

const SENTENCE =
  'nothing was changed: this would write Deployment/shop, and in namespace b your access is view, which cannot write'

const cluster = {
  id: 7,
  name: 'prod',
  connection_mode: 'agent',
  agent_attached: true,
  k8s_role: 'edit',
  namespaces: [],
} as unknown as Cluster
const release = (revision: number) =>
  ({ name: 'shop', namespace: 'a', revision, status: 'deployed' }) as HelmRelease

const api = vi.hoisted(() => ({ write: vi.fn() }))

vi.mock('../api/client', async (original) => ({
  ...(await original<typeof import('../api/client')>()),
  fetchHelmValues: async () => ({ release: release(2), yaml: 'a: 1' }),
  fetchHelmHistory: async () => ({ release: release(2), history: [release(2), release(1)] }),
  installHelmRelease: api.write,
  uninstallHelmRelease: api.write,
  updateHelmValues: api.write,
  upgradeHelmRelease: api.write,
  rollbackHelmRelease: api.write,
}))
vi.mock('../state/confirm-context', () => ({ useConfirm: () => async () => true }))
vi.mock('../state/result-context', () => ({ useResult: () => () => {} }))
vi.mock('./HelmChartPicker', () => ({
  HelmChartPicker: ({ onChange }: { onChange: (next: object) => void }) => (
    <button type="button" onClick={() => onChange({ repository: 'r', chart: 'shop', version: '1' })}>
      pick
    </button>
  ),
}))

const refusal = () => {
  const config = { headers: new AxiosHeaders() }
  return new AxiosError('403', 'ERR_BAD_REQUEST', config, null, {
    status: 403,
    statusText: 'Forbidden',
    headers: {},
    config,
    data: { error: SENTENCE },
  })
}

beforeEach(() => {
  api.write.mockReset()
  api.write.mockRejectedValue(refusal())
})
afterEach(cleanup)

const press = async (name: string | RegExp) =>
  fireEvent.click(await screen.findByRole('button', { name }))

async function refused() {
  expect((await screen.findByRole('alert')).textContent).toBe(SENTENCE)
  expect(api.write).toHaveBeenCalled()
  expect(screen.queryByText(/failed|stopped partway|is deployed/i)).toBeNull()
}

it('install', async () => {
  render(
    <HelmInstallSheet cluster={cluster} namespaces={['a']} namespace="a" onClose={() => {}} onInstalled={() => {}} />,
  )
  await press('pick')
  fireEvent.change(screen.getByLabelText('Release name'), { target: { value: 'shop' } })
  await press(/^Install/)
  await refused()
})

it('uninstall', async () => {
  render(<HelmUninstallSheet cluster={cluster} release={release(2)} onClose={() => {}} />)
  await press('Uninstall')
  await refused()
})

it('values', async () => {
  render(<HelmValuesPanel cluster={cluster} release={release(2)} />)
  await press('Edit values')
  fireEvent.change(screen.getByRole('textbox'), { target: { value: 'a: 2' } })
  await press('Save as revision 3')
  await refused()
})

it('upgrade', async () => {
  render(<HelmValuesPanel cluster={cluster} release={release(2)} />)
  await press('Upgrade chart')
  await press('pick')
  await press('Upgrade to revision 3')
  await refused()
})

it('rollback, and drops the report of the run before it', async () => {
  api.write.mockResolvedValueOnce({ release: release(3), yaml: '', objects: [] })
  render(<HelmHistoryPanel cluster={cluster} release={release(2)} />)
  // The row's button opens the confirmation, whose own button is drawn above it.
  const rollBack = async () => {
    await press('Roll back to revision 1')
    fireEvent.click(screen.getAllByRole('button', { name: 'Roll back to revision 1' })[0]!)
  }
  await rollBack()
  await screen.findByText(/is deployed/)
  await rollBack()
  await refused()
})
