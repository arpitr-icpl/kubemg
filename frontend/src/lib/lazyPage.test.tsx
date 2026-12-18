/**
 * @vitest-environment jsdom
 */
import { act, cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { PageBoundary } from '../components/PageBoundary'
import { lazyPage } from './lazyPage'

afterEach(cleanup)

const Hello = ({ name }: { name: string }) => <p>hello {name}</p>

it('draws a page it has already fetched at once', async () => {
  const load = vi.fn(async () => Hello)
  const Page = lazyPage(load)
  await Page.preload()

  render(
    <PageBoundary at="/a" fallback={<p>waiting</p>}>
      <Page name="there" />
    </PageBoundary>,
  )
  // No await: a frame of fallback is the thing this exists to avoid.
  expect(screen.getByText('hello there')).toBeTruthy()
  expect(load).toHaveBeenCalledTimes(1)
})

it('waits for one it has not', async () => {
  const Page = lazyPage(async () => Hello)
  await act(async () => {
    render(
      <PageBoundary at="/a" fallback={<p>waiting</p>}>
        <Page name="there" />
      </PageBoundary>,
    )
  })
  expect(screen.getByText('hello there')).toBeTruthy()
})

it('asks again for a page whose preload failed', async () => {
  let online = false
  const Page = lazyPage(async () => {
    if (!online) throw new Error('offline')
    return Hello
  })
  await Page.preload()
  online = true

  await act(async () => {
    render(
      <PageBoundary at="/a">
        <Page name="again" />
      </PageBoundary>,
    )
  })
  expect(screen.getByText('hello again')).toBeTruthy()
})

it('offers a reload for a page that is gone, and lets the reader move on', async () => {
  const quiet = vi.spyOn(console, 'error').mockImplementation(() => {})
  const Gone = lazyPage<object>(async () => {
    throw new Error('404')
  })
  let view!: ReturnType<typeof render>
  await act(async () => {
    view = render(
      <PageBoundary at="/gone">
        <Gone />
      </PageBoundary>,
    )
  })
  expect(screen.getByRole('alert').textContent).toContain('could not be opened')
  expect(screen.getByRole('button', { name: 'Reload' })).toBeTruthy()

  view.rerender(
    <PageBoundary at="/b">
      <Hello name="elsewhere" />
    </PageBoundary>,
  )
  expect(screen.getByText('hello elsewhere')).toBeTruthy()
  quiet.mockRestore()
})
