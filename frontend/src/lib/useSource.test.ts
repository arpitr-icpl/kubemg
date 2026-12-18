import { describe, expect, it } from 'vitest'

import type { ObservabilitySource } from '../api/types'
import { sourceState } from './useSource'

const source = (kind: string, enabled: boolean) => ({ kind, enabled }) as ObservabilitySource

describe('sourceState', () => {
  it('waits for the registration before anything is asked', () => {
    expect(sourceState(undefined, 'metrics', false)).toBe('loading')
  })

  it('is on only for an enabled source of that kind', () => {
    expect(sourceState([source('metrics', true)], 'metrics', false)).toBe('on')
    expect(sourceState([source('metrics', false)], 'metrics', false)).toBe('off')
    expect(sourceState([source('logs', true)], 'metrics', false)).toBe('off')
    expect(sourceState([], 'metrics', false)).toBe('off')
  })

  it('asks anyway when the registration could not be read', () => {
    expect(sourceState(undefined, 'metrics', true)).toBe('on')
  })
})
