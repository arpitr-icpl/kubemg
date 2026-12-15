/**
 * @vitest-environment jsdom
 */
import { act, cleanup, render, screen } from '@testing-library/react'
import { memo } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { Age } from './primitives'

/*
 * A list row is memoized against its data, so it does not redraw while the data
 * stands still. Its age has to move on anyway: "just now" on a pod that has been
 * running for an hour is wrong in the one column that is about time.
 */

afterEach(() => {
  cleanup()
  vi.useRealTimers()
})

let rowRenders = 0
const Row = memo(function Row({ iso }: { iso: string }) {
  rowRenders++
  return <Age iso={iso} />
})

describe('Age', () => {
  it('moves on by itself inside a row that does not redraw', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-01T10:00:00Z'))
    render(<Row iso="2026-12-01T09:59:50Z" />)
    expect(screen.getByText('just now')).toBeTruthy()

    act(() => vi.advanceTimersByTime(5 * 60_000))

    expect(screen.getByText('5m ago')).toBeTruthy()
    expect(rowRenders).toBe(1)
  })
})
