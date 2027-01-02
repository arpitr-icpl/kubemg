/**
 * @vitest-environment jsdom
 */
import { act, cleanup, renderHook, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { Cluster } from '../api/types'
import { useFleetRead } from './useFleetRead'

const fleet = (...ids: number[]) => ids.map((id) => ({ id }) as Cluster)

afterEach(cleanup)

describe('useFleetRead', () => {
  it('asks each cluster once, and only the one that joins later', async () => {
    const read = vi.fn((id: number) => Promise.resolve(`answer ${id}`))
    const view = renderHook(({ clusters }) => useFleetRead(clusters, read), {
      initialProps: { clusters: fleet(1, 2) },
    })
    expect(view.result.current.reading).toBe(true)
    await waitFor(() => expect(view.result.current.reading).toBe(false))

    view.rerender({ clusters: fleet(2, 3) })
    await waitFor(() => expect(Object.keys(view.result.current.answers)).toEqual(['2', '3']))
    expect(read.mock.calls.map(([id]) => id)).toEqual([1, 2, 3])
  })

  it('keeps a failure as that cluster’s answer', async () => {
    const read = (id: number) => (id === 1 ? Promise.reject(new Error('away')) : Promise.resolve('ok'))
    const view = renderHook(() => useFleetRead(fleet(1, 2), read))
    await waitFor(() => expect(view.result.current.reading).toBe(false))
    expect(view.result.current.answers[1].status).toBe('rejected')
    expect(view.result.current.answers[2].status).toBe('fulfilled')
  })

  it('asks everyone again on refresh, and replaces a good answer with a failed one', async () => {
    const read = vi.fn(() => Promise.resolve('ok'))
    const view = renderHook(() => useFleetRead(fleet(1), read))
    await waitFor(() => expect(view.result.current.reading).toBe(false))

    read.mockRejectedValueOnce(new Error('away'))
    act(() => view.result.current.refresh())
    await waitFor(() => expect(view.result.current.answers[1].status).toBe('rejected'))
    expect(read).toHaveBeenCalledTimes(2)
  })

  it('drops the answers to another question', async () => {
    const view = renderHook(
      ({ days }) => useFleetRead(fleet(1), () => Promise.resolve(days), String(days)),
      { initialProps: { days: 7 } },
    )
    await waitFor(() => expect(view.result.current.answers[1]).toMatchObject({ value: 7 }))
    view.rerender({ days: 30 })
    await waitFor(() => expect(view.result.current.answers[1]).toMatchObject({ value: 30 }))
  })
})
