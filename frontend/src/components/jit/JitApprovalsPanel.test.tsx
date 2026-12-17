/**
 * @vitest-environment jsdom
 */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import type { JitRequest } from '../../api/types'
import { JitApprovalsPanel } from './JitApprovalsPanel'

const api = vi.hoisted(() => ({
  fetchJitRequests: vi.fn(),
  rejectJitRequest: vi.fn(),
  revokeJitRequest: vi.fn(),
  approveJitRequest: vi.fn(),
  errorMessage: (_: unknown, fallback: string) => fallback,
}))
vi.mock('../../api/client', () => api)
vi.mock('../../state/auth-context', () => ({ useAuth: () => ({ user: { id: 1 } }) }))
vi.mock('./JitRequestModal', () => ({ JitRequestModal: () => null }))

const request = {
  id: 'r1',
  requester_id: 2,
  requester_username: 'ayse',
  cluster_id: 3,
  cluster_name: 'payments',
  requested_role: 'edit',
  namespaces: [],
  reason: 'incident',
  duration_minutes: 60,
  status: 'pending',
  active: false,
  remaining_seconds: 0,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
} as unknown as JitRequest

beforeEach(() => {
  api.fetchJitRequests.mockResolvedValue({ requests: [request], can_approve: true, durations: [] })
  api.rejectJitRequest.mockReset().mockResolvedValue(request)
})
afterEach(cleanup)

describe('JitApprovalsPanel', () => {
  it('rejects with the reason typed in the dialog', async () => {
    render(<JitApprovalsPanel />)
    fireEvent.click(await screen.findByRole('button', { name: 'Reject' }))
    expect(screen.getByRole('alertdialog')).toBeTruthy()
    fireEvent.change(screen.getByLabelText('Reason (optional)'), { target: { value: ' use staging ' } })
    fireEvent.click(screen.getAllByRole('button', { name: 'Reject' }).at(-1)!)
    await waitFor(() => expect(api.rejectJitRequest).toHaveBeenCalledWith('r1', 'use staging'))
  })

  it('decides nothing when the dialog is cancelled', async () => {
    render(<JitApprovalsPanel />)
    fireEvent.click(await screen.findByRole('button', { name: 'Reject' }))
    fireEvent.click(screen.getByRole('button', { name: 'Cancel' }))
    expect(screen.queryByRole('alertdialog')).toBeNull()
    expect(api.rejectJitRequest).not.toHaveBeenCalled()
  })

  it('draws only the bands that hold something', async () => {
    render(<JitApprovalsPanel />)
    await screen.findByRole('heading', { name: 'Waiting' })
    expect(screen.queryByRole('heading', { name: 'Elevations in force' })).toBeNull()
    expect(screen.queryByRole('heading', { name: 'Decided' })).toBeNull()
  })
})
