import { describe, expect, it } from 'vitest'

import { FLEET_READS_AT_ONCE, fanOut } from './fanOut'

const tick = () => new Promise((resolve) => setTimeout(resolve, 0))

describe('fanOut', () => {
  it('reads every item once and never more than the limit together', async () => {
    const items = Array.from({ length: 40 }, (_, index) => index)
    const asked: number[] = []
    const answered: number[] = []
    let open = 0
    let most = 0

    await fanOut(
      items,
      async (item) => {
        asked.push(item)
        most = Math.max(most, ++open)
        await tick()
        open--
        return item
      },
      (item) => answered.push(item),
      new AbortController().signal,
    )

    expect(asked).toEqual(items)
    expect(answered.toSorted((a, b) => a - b)).toEqual(items)
    expect(most).toBe(FLEET_READS_AT_ONCE)
  })

  it('hands over a failure and goes on', async () => {
    const outcomes: Record<number, string> = {}
    await fanOut(
      [1, 2, 3],
      (item) => (item === 2 ? Promise.reject(new Error('gone')) : Promise.resolve(item)),
      (item, result) => {
        outcomes[item] = result.status
      },
      new AbortController().signal,
      1,
    )
    expect(outcomes).toEqual({ 1: 'fulfilled', 2: 'rejected', 3: 'fulfilled' })
  })

  it('starts nothing and hands nothing over after an abort', async () => {
    const controller = new AbortController()
    const asked: number[] = []
    const answered: number[] = []
    const done = fanOut(
      [1, 2, 3, 4],
      async (item) => {
        asked.push(item)
        await tick()
      },
      (item) => answered.push(item),
      controller.signal,
      2,
    )
    controller.abort()
    await done
    expect(asked).toEqual([1, 2])
    expect(answered).toEqual([])
  })
})
