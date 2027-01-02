/*
 * One read per cluster, for a page that asks the whole fleet.
 *
 * Every cluster's answer comes down its own tunnel, so each agent is asked once
 * however large the fleet is. What grows with the fleet is how many reads are
 * open together, in the browser and on the server. That is what is bounded here:
 * the rest wait for a place, and none is left out.
 */

/** How many clusters a fleet page reads at the same time. */
export const FLEET_READS_AT_ONCE = 6

/**
 * Reads each item, at most `atOnce` together, and hands over each answer as it
 * lands. One that fails is an answer too and never stops the others. After an
 * abort no further read starts and nothing more is handed over.
 */
export async function fanOut<Item, Answer>(
  items: readonly Item[],
  read: (item: Item) => Promise<Answer>,
  settle: (item: Item, result: PromiseSettledResult<Answer>) => void,
  signal: AbortSignal,
  atOnce = FLEET_READS_AT_ONCE,
): Promise<void> {
  let next = 0

  async function lane() {
    while (next < items.length && !signal.aborted) {
      const item = items[next++]
      const [result] = await Promise.allSettled([read(item)])
      if (!signal.aborted) settle(item, result)
    }
  }

  await Promise.all(Array.from({ length: Math.min(atOnce, items.length) }, lane))
}
