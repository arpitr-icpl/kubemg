/**
 * @vitest-environment jsdom
 */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { fetchWorkloadAutoscaler, scaleWorkload } from '../api/client'
import type { Cluster } from '../api/types'
import { followWrite } from '../lib/live'
import { WorkloadActionDialog } from './WorkloadActionDialog'
import type { WorkloadActionTarget } from './WorkloadActionDialog'

vi.mock('../api/client', () => ({
  fetchWorkloadAutoscaler: vi.fn(),
  restartWorkload: vi.fn(),
  scaleWorkload: vi.fn(),
  errorMessage: (_err: unknown, fallback: string) => fallback,
}))
const report = vi.fn()
vi.mock('../state/result-context', () => ({ useResult: () => report }))
vi.mock('../lib/live', () => ({ followWrite: vi.fn() }))

const cluster = { id: 7, name: 'prod' } as Cluster
const target: WorkloadActionTarget = {
  action: 'scale',
  kind: 'deployments',
  label: 'Deployment',
  name: 'api',
  namespace: 'shop',
  replicas: 2,
}

beforeEach(() => {
  report.mockClear()
  vi.mocked(followWrite).mockClear()
  vi.mocked(fetchWorkloadAutoscaler).mockResolvedValue({} as never)
})
afterEach(cleanup)

it('scales, closes and has the page re-read', async () => {
  vi.mocked(scaleWorkload).mockResolvedValue({ message: 'api scaled to 5' } as never)
  const onClose = vi.fn()
  render(<WorkloadActionDialog cluster={cluster} target={target} onClose={onClose} />)

  const replicas = screen.getByLabelText('Replicas') as HTMLInputElement
  expect(replicas.value).toBe('2')
  expect(document.activeElement).toBe(replicas)
  fireEvent.change(replicas, { target: { value: '5' } })
  fireEvent.submit(replicas.form as HTMLFormElement)

  await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
  expect(scaleWorkload).toHaveBeenCalledWith(7, 'deployments', 'api', 'shop', 5)
  expect(followWrite).toHaveBeenCalledTimes(1)
  expect(report).toHaveBeenCalledWith({ tone: 'ok', title: 'Scaled', body: 'api scaled to 5' })
})

it('stays open with the refusal, and can be tried again', async () => {
  vi.mocked(scaleWorkload).mockRejectedValue(new Error('403'))
  const onClose = vi.fn()
  render(<WorkloadActionDialog cluster={cluster} target={target} onClose={onClose} />)
  fireEvent.click(screen.getByRole('button', { name: 'Scale' }))

  expect(await screen.findByText('The cluster refused to scale this workload.')).toBeTruthy()
  expect((screen.getByRole('button', { name: 'Scale' }) as HTMLButtonElement).disabled).toBe(false)
  expect(onClose).not.toHaveBeenCalled()
  expect(followWrite).not.toHaveBeenCalled()
})

it('makes up no count while the current one is still being read', () => {
  const { rerender } = render(
    <WorkloadActionDialog
      cluster={cluster}
      target={{ ...target, replicas: undefined }}
      onClose={() => {}}
    />,
  )
  const replicas = screen.getByLabelText('Replicas') as HTMLInputElement
  expect(replicas.value).toBe('')
  expect((screen.getByRole('button', { name: 'Scale' }) as HTMLButtonElement).disabled).toBe(true)
  expect(screen.queryByText(/Enter a whole number/)).toBeNull()

  rerender(<WorkloadActionDialog cluster={cluster} target={target} onClose={() => {}} />)
  expect(replicas.value).toBe('2')
})
