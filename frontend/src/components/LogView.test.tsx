/**
 * @vitest-environment jsdom
 */
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { StreamRefused } from '../api/client'
import { LogView } from './LogView'

beforeEach(() => {
  Element.prototype.scrollIntoView = () => {}
})
afterEach(cleanup)

const press = (name: string) => fireEvent.click(screen.getByRole('button', { name }))
const lines = () => screen.getByLabelText('Log lines').textContent

/** A followed response the test writes to and ends. */
function stream() {
  let sink!: ReadableStreamDefaultController<Uint8Array>
  const body = new ReadableStream<Uint8Array>({ start: (controller) => void (sink = controller) })
  return {
    response: new Response(body),
    write: (text: string) => sink.enqueue(new TextEncoder().encode(text)),
    end: () => sink.close(),
  }
}

it('keeps the lines and says so when a followed log is ended by the server', async () => {
  const read = vi.fn(async () => 'old line')
  const live = stream()
  render(<LogView source={{ tail: 500, read, follow: async () => live.response }} />)
  await waitFor(() => expect(lines()).toBe('old line'))
  expect(screen.getByText('last 500 lines')).toBeTruthy()

  press('Follow')
  live.write('new line')
  await waitFor(() => expect(lines()).toBe('new line'))
  expect(screen.getByText('streaming')).toBeTruthy()

  live.end()
  expect(await screen.findByText(/The stream ended/)).toBeTruthy()
  expect(screen.queryByText('streaming')).toBeNull()
  expect(lines()).toBe('new line')
  expect(read).toHaveBeenCalledTimes(1)
})

it('shows why a stream was refused, and does not read it away', async () => {
  const read = vi.fn(async () => 'old line')
  const follow = async () => {
    throw new StreamRefused('Your access has ended.')
  }
  render(<LogView source={{ tail: 500, read, follow }} />)
  await waitFor(() => expect(lines()).toBe('old line'))
  press('Follow')
  expect((await screen.findByRole('alert')).textContent).toBe('Your access has ended.')
  expect(screen.getByRole('button', { name: 'Follow' })).toBeTruthy()
  expect(read).toHaveBeenCalledTimes(1)
})

it('closes the stream when following is stopped', async () => {
  let signal: AbortSignal | undefined
  const follow = (given: AbortSignal) => {
    signal = given
    return Promise.resolve(stream().response)
  }
  render(<LogView source={{ tail: 500, read: async () => 'a', follow }} />)
  press('Follow')
  await waitFor(() => expect(signal).toBeDefined())
  press('Stop following')
  expect(signal?.aborted).toBe(true)
})

it('offers no follow where there is nothing to follow, and never calls a failure empty', async () => {
  const read = async () => {
    throw new StreamRefused('No previous run.')
  }
  render(<LogView source={{ tail: 500, read }} />)
  expect((await screen.findByRole('alert')).textContent).toBe('No previous run.')
  expect(screen.queryByRole('button', { name: 'Follow' })).toBeNull()
  expect(lines()).toBe('Nothing to show.')
})

it('opens at the newest line, and stays put once Tail is off', async () => {
  const scrolled = vi.spyOn(Element.prototype, 'scrollIntoView')
  const read = vi.fn(async () => 'one\ntwo')
  render(<LogView source={{ tail: 500, read }} />)
  await waitFor(() => expect(lines()).toBe('one\ntwo'))
  expect(scrolled).toHaveBeenCalled()

  press('Tail')
  scrolled.mockClear()
  read.mockResolvedValue('one\ntwo\nthree')
  press('Reload')
  await waitFor(() => expect(lines()).toBe('one\ntwo\nthree'))
  expect(scrolled).not.toHaveBeenCalled()
})

it('scrolls to each new line while following, and not once Tail is off', async () => {
  const at: string[] = []
  vi.spyOn(Element.prototype, 'scrollIntoView').mockImplementation(function (this: Element) {
    // Called after the line is drawn, on the end of the lines, or it stops one short.
    at.push(this.parentElement?.textContent ?? '')
    expect(this).toBe(this.parentElement?.lastElementChild)
  })
  const live = stream()
  render(<LogView source={{ tail: 500, read: async () => 'old', follow: async () => live.response }} />)
  await waitFor(() => expect(at.at(-1)).toContain('old'))
  press('Follow')
  live.write('first\n')
  await waitFor(() => expect(at.at(-1)).toContain('first'))
  live.write('second\n')
  await waitFor(() => expect(at.at(-1)).toContain('second'))

  press('Tail')
  at.length = 0
  live.write('third\n')
  await waitFor(() => expect(lines()).toContain('third'))
  expect(at).toEqual([])
  press('Tail')
  expect(at.at(-1)).toContain('third')
})
