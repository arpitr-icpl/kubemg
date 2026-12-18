/**
 * @vitest-environment jsdom
 */
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { InfoTip } from './primitives'

/*
 * A tip is drawn outside whatever clips it, and it can be opened and put away
 * by pointer, by keyboard and by a click (Safari does not focus a button on
 * click), and dismissed without moving either (WCAG 1.4.13).
 */

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  vi.restoreAllMocks()
})

function setup() {
  render(
    <div className="overflow-hidden" data-testid="card">
      <InfoTip label="About burst" tip="How many calls may go at once." />
    </div>,
  )
  return {
    button: screen.getByRole('button', { name: 'About burst' }),
    tip: () => screen.getByRole('tooltip', { hidden: true }),
  }
}

describe('InfoTip', () => {
  it('draws its tip outside the box that would clip it', () => {
    const { button, tip } = setup()
    expect(button.getAttribute('aria-describedby')).toBe(tip().id)
    expect(screen.getByTestId('card').contains(tip())).toBe(false)
    expect(tip().hidden).toBe(true)
  })

  it('opens on focus and closes on Escape without moving focus', () => {
    const { button, tip } = setup()
    act(() => button.focus())
    expect(tip().hidden).toBe(false)

    fireEvent.keyDown(document, { key: 'Escape' })
    expect(tip().hidden).toBe(true)
    expect(document.activeElement).toBe(button)
  })

  it('takes the Escape it closes on, so a sheet under it stays open', () => {
    const { button, tip } = setup()
    const sheet = vi.fn()
    window.addEventListener('keydown', sheet)
    act(() => button.focus())

    fireEvent.keyDown(document, { key: 'Escape' })
    expect(tip().hidden).toBe(true)
    expect(sheet).not.toHaveBeenCalled()

    fireEvent.keyDown(document, { key: 'Escape' })
    expect(sheet).toHaveBeenCalledTimes(1)
    window.removeEventListener('keydown', sheet)
  })

  it('stays open while the pointer crosses onto the tip', () => {
    vi.useFakeTimers()
    const { button, tip } = setup()
    fireEvent.pointerEnter(button.parentElement as HTMLElement)
    expect(tip().hidden).toBe(false)

    fireEvent.pointerLeave(button.parentElement as HTMLElement)
    fireEvent.pointerEnter(tip())
    act(() => vi.advanceTimersByTime(500))
    expect(tip().hidden).toBe(false)

    fireEvent.pointerLeave(tip())
    act(() => vi.advanceTimersByTime(500))
    expect(tip().hidden).toBe(true)
  })

  it('holds open on a click until a second click or a press elsewhere', () => {
    const { button, tip } = setup()
    fireEvent.click(button)
    expect(tip().hidden).toBe(false)
    fireEvent.click(button)
    expect(tip().hidden).toBe(true)

    fireEvent.click(button)
    fireEvent.pointerDown(document.body)
    expect(tip().hidden).toBe(true)
  })

  it('says so in development when a tip holds something to click', () => {
    const error = vi.spyOn(console, 'error').mockImplementation(() => undefined)
    render(
      <InfoTip
        label="About datasources"
        tip={
          <>
            No datasource. <button type="button">Configure</button>
          </>
        }
      />,
    )
    expect(error).toHaveBeenCalledWith(expect.stringContaining('About datasources'))
  })
})
