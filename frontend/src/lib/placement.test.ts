import { describe, expect, it } from 'vitest'

import { panelLeft } from './placement'

describe('panelLeft', () => {
  it('starts under the trigger when there is room', () => {
    expect(panelLeft(40, 256, 1280)).toBe(40)
  })

  it('moves left to stay on screen when the trigger is near the right edge', () => {
    // A wrapped filter bar on a phone: the panel ends 8px from the edge.
    expect(panelLeft(300, 256, 375)).toBe(375 - 256 - 8)
  })

  it('pins to the left edge on a viewport narrower than the panel', () => {
    // The panel's own max-width caps it at the viewport less 16px, so pinned
    // here it ends 8px from the right edge too.
    expect(panelLeft(100, 256, 240)).toBe(8)
  })
})
