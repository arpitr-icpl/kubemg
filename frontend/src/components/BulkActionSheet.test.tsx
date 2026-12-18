/**
 * @vitest-environment jsdom
 */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { deleteResourceObject } from '../api/client'
import type { Cluster } from '../api/types'
import type { SelectedRow } from '../lib/selection'
import { followWrite } from '../lib/live'
import { BulkActionSheet } from './BulkActionSheet'

/*
 * The managed-by notice on a selection. A selection has no describe behind it,
 * so what manages each row comes off the list row; asserted here is that it is
 * said before the click, against the rows it is about, and only for the acts
 * the manager actually runs into.
 */

vi.mock('../api/client', () => ({
  deleteResourceObject: vi.fn(),
  restartWorkload: vi.fn(),
  runCronJob: vi.fn(),
  setNodeSchedulable: vi.fn(),
  suspendWorkload: vi.fn(),
  errorMessage: (_err: unknown, fallback: string) => fallback,
}))

const report = vi.fn()
vi.mock('../state/result-context', () => ({ useResult: () => report }))
vi.mock('../lib/live', () => ({ followWrite: vi.fn() }))

beforeEach(() => {
  report.mockClear()
  vi.mocked(followWrite).mockClear()
  vi.mocked(deleteResourceObject).mockReset()
})

const cluster = { id: 7, name: 'prod' } as Cluster

const rows: SelectedRow[] = [
  {
    key: 'deployments/shop/api',
    kind: 'deployments',
    label: 'Deployment',
    name: 'api',
    namespace: 'shop',
    managedBy: { manager: 'argocd', name: 'shop', reverts: false },
  },
  {
    key: 'deployments/shop/worker',
    kind: 'deployments',
    label: 'Deployment',
    name: 'worker',
    namespace: 'shop',
  },
]

afterEach(cleanup)

describe('BulkActionSheet', () => {
  it('says which selected rows something else manages before a delete', () => {
    render(<BulkActionSheet cluster={cluster} action="delete" rows={rows} onClose={() => {}} />)

    expect(screen.getByText(/1 of the 2 selected may be recreated/)).toBeTruthy()
    expect(screen.getByText('Managed by Argo CD application shop')).toBeTruthy()
    // The unmanaged row is not marked.
    expect(screen.getAllByText(/^Managed by/)).toHaveLength(1)
  })

  it('says nothing about a restart a GitOps tool leaves alone', () => {
    render(<BulkActionSheet cluster={cluster} action="restart" rows={rows} onClose={() => {}} />)

    expect(screen.queryByText(/selected/)).toBeNull()
    expect(screen.queryByText(/^Managed by/)).toBeNull()
  })

  it('closes on a run that landed, says so once and has the page re-read', async () => {
    vi.mocked(deleteResourceObject).mockResolvedValue({ message: 'marked' } as never)
    const onClose = vi.fn()
    render(
      <BulkActionSheet cluster={cluster} action="delete" rows={rows.slice(0, 1)} onClose={onClose} />,
    )
    // A destructive question opens on the way out of it.
    expect(document.activeElement?.textContent).toBe('Cancel')
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))

    await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1))
    expect(report).toHaveBeenCalledWith({ tone: 'ok', title: 'Marked for deletion', body: 'api' })
    expect(followWrite).toHaveBeenCalledTimes(1)
  })

  it('stays open to say what was refused, and re-reads for what was not', async () => {
    vi.mocked(deleteResourceObject)
      .mockResolvedValueOnce({ message: 'marked' } as never)
      .mockRejectedValueOnce(new Error('403'))
    const onClose = vi.fn()
    render(<BulkActionSheet cluster={cluster} action="delete" rows={rows} onClose={onClose} />)
    fireEvent.click(screen.getByRole('button', { name: 'Delete 2 Deployments' }))

    expect(await screen.findByText(/1 of 2 went through, 1 refused/)).toBeTruthy()
    expect(screen.getByText('The cluster refused this.')).toBeTruthy()
    expect(onClose).not.toHaveBeenCalled()
    expect(followWrite).toHaveBeenCalledTimes(1)
  })

  it('leaves the page alone when nothing landed', async () => {
    vi.mocked(deleteResourceObject).mockRejectedValue(new Error('403'))
    render(
      <BulkActionSheet cluster={cluster} action="delete" rows={rows.slice(0, 1)} onClose={() => {}} />,
    )
    fireEvent.click(screen.getByRole('button', { name: 'Delete' }))
    expect(await screen.findByText('The cluster refused this.')).toBeTruthy()
    expect(followWrite).not.toHaveBeenCalled()
  })
})
