import { describe, expect, it } from 'vitest'

import type { PodContainer } from '../api/types'
import { amount, resizeChanges, resizeErrors, resizeForm, resizeRestarts } from './podResize'

const MI = 1024 ** 2

const container = (over: Partial<PodContainer> = {}): PodContainer => ({
  name: 'app',
  image: 'app:1',
  ready: true,
  restarts: 0,
  state: 'running',
  cpu_request_millicores: 250,
  cpu_limit_millicores: 1000,
  memory_request_bytes: 256 * MI,
  memory_limit_bytes: 0,
  ...over,
})

describe('resizeForm', () => {
  it('writes what the container holds the way a manifest does', () => {
    expect(resizeForm(container())).toEqual({
      cpu_request: '250m',
      cpu_limit: '1',
      memory_request: '256Mi',
      memory_limit: '',
    })
  })

  it('never rounds, so opening the form is not a change', () => {
    for (const bytes of [128_000_000, 1536 * MI, 1024 ** 3, 1023, 5 * 1024]) {
      const was = resizeForm(container({ memory_request_bytes: bytes }))
      expect(amount('memory', was.memory_request)).toBe(bytes)
    }
  })
})

describe('resizeErrors', () => {
  const was = resizeForm(container())

  it('accepts an untouched form and a first limit', () => {
    expect(resizeErrors(was, was)).toEqual({})
    expect(resizeErrors(was, { ...was, memory_limit: '512Mi' })).toEqual({})
  })

  it('says which field is wrong', () => {
    expect(Object.keys(resizeErrors(was, { ...was, cpu_request: '250Mi' }))).toEqual(['cpu_request'])
    expect(Object.keys(resizeErrors(was, { ...was, memory_limit: '512MB' }))).toEqual(['memory_limit'])
    expect(Object.keys(resizeErrors(was, { ...was, cpu_limit: '0' }))).toEqual(['cpu_limit'])
  })

  it('refuses a value taken away, which the cluster cannot do', () => {
    expect(resizeErrors(was, { ...was, cpu_limit: '' }).cpu_limit).toContain('Cannot be removed')
    expect(resizeErrors(was, { ...was, memory_limit: '' })).toEqual({})
  })

  it('catches memory typed without its unit, and a request over its limit', () => {
    expect(resizeErrors(was, { ...was, memory_limit: '512' }).memory_limit).toContain('unit')
    expect(resizeErrors(was, { ...was, cpu_request: '2' }).cpu_limit).toContain('at least')
  })
})

describe('resizeChanges', () => {
  const was = resizeForm(container())

  it('sends only what is a different amount', () => {
    expect(resizeChanges(was, was)).toEqual({})
    expect(resizeChanges(was, { ...was, cpu_limit: '1000m' })).toEqual({})
    expect(resizeChanges(was, { ...was, cpu_limit: ' 2 ', memory_limit: '1Gi' })).toEqual({
      cpu_limit: '2',
      memory_limit: '1Gi',
    })
  })
})

describe('resizeRestarts', () => {
  it('names only a resource that is both changed and restarts', () => {
    const policy = container({ resize_restarts: ['memory'] })
    expect(resizeRestarts(policy, { cpu_limit: '2' })).toEqual([])
    expect(resizeRestarts(policy, { memory_limit: '1Gi' })).toEqual(['memory'])
    expect(resizeRestarts(container(), { memory_limit: '1Gi' })).toEqual([])
  })
})
