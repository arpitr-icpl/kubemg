/**
 * @vitest-environment jsdom
 */
import { act, cleanup, render, screen } from '@testing-library/react'
import { memo } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { formatInstant, relativeAge } from '../lib/time'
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
  it('renders the relative form as visible text', () => {
    const iso = new Date(Date.now() - 5 * 60_000).toISOString()
    render(<Age iso={iso} />)
    expect(screen.getByText(relativeAge(iso))).toBeTruthy()
  })

  it('sets the title to formatInstant so hovering shows the exact instant', () => {
    const iso = new Date(Date.now() - 3 * 3_600_000).toISOString()
    render(<Age iso={iso} />)
    expect(screen.getByText(relativeAge(iso)).getAttribute('title')).toBe(formatInstant(iso))
  })

  it('sets dateTime to the original ISO string', () => {
    const iso = new Date(Date.now() - 86_400_000).toISOString()
    render(<Age iso={iso} />)
    expect(screen.getByText(relativeAge(iso)).getAttribute('datetime')).toBe(iso)
  })

  it('renders "never" for undefined without a time element', () => {
    const { container } = render(<Age iso={undefined} />)
    expect(screen.getByText('never')).toBeTruthy()
    expect(container.querySelector('time')).toBeNull()
  })

  it('renders future timestamps correctly', () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-12-01T10:00:00Z'))
    render(<Age iso="2026-12-02T06:00:00Z" />)
    expect(screen.getByText('in 20h')).toBeTruthy()
  })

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
