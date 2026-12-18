/**
 * @vitest-environment jsdom
 */
import { act, cleanup, render } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { followWrite, setLiveEnabled, useLiveTick } from './live'
import { useCachedQuery } from './query'

beforeEach(() => vi.useFakeTimers())
afterEach(() => {
  cleanup()
  setLiveEnabled(true)
  vi.useRealTimers()
})

function Ticking({ run, follow }: { run: () => void; follow?: boolean }) {
  useLiveTick(run, { follow })
  return null
}

it('re-reads what is on screen now and while the cluster catches up', async () => {
  const run = vi.fn()
  const fleet = vi.fn()
  // Paused updates do not stop it: somebody just asked for this.
  setLiveEnabled(false)
  render(
    <>
      <Ticking run={run} />
      <Ticking run={fleet} follow={false} />
    </>,
  )
  followWrite()
  await act(() => vi.advanceTimersByTimeAsync(0))
  expect(run).toHaveBeenCalledTimes(1)
  await act(() => vi.advanceTimersByTimeAsync(40_000))
  expect(run).toHaveBeenCalledTimes(4)
  expect(fleet).not.toHaveBeenCalled()
})

it('starts over rather than piling up when one write follows another', async () => {
  const run = vi.fn()
  setLiveEnabled(false)
  render(<Ticking run={run} />)
  followWrite()
  followWrite()
  await act(() => vi.advanceTimersByTimeAsync(40_000))
  expect(run).toHaveBeenCalledTimes(4)
})

it('replaces an answer read a moment before the write, without a loading state', async () => {
  let pods = ['a', 'b']
  const seen: string[] = []
  function List() {
    const list = useCachedQuery('follow-write|pods', async () => pods, { live: true })
    seen.push(list.loading ? 'loading' : `${list.data?.join()}${list.revalidating ? ' busy' : ''}`)
    return null
  }
  render(<List />)
  await act(() => vi.advanceTimersByTimeAsync(10))
  pods = ['b']
  followWrite()
  await act(() => vi.advanceTimersByTimeAsync(10))
  expect([...new Set(seen)]).toEqual(['loading', 'a,b', 'b'])
})
