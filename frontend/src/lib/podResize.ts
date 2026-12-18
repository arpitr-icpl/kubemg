import type { PodContainer } from '../api/types'

/*
 * What the resize form holds, and what it sends.
 *
 * The quantities are text, written as a manifest writes them, because that is
 * what the cluster takes and what somebody reads back on the YAML tab. Only a
 * value that changed is sent: what is left alone stays the cluster's.
 */

export type ResizeField = 'cpu_request' | 'cpu_limit' | 'memory_request' | 'memory_limit'

export type ResizeForm = Record<ResizeField, string>

export const RESIZE_FIELDS: ReadonlyArray<{
  field: ResizeField
  label: string
  resource: 'cpu' | 'memory'
}> = [
  { field: 'cpu_request', label: 'CPU request', resource: 'cpu' },
  { field: 'cpu_limit', label: 'CPU limit', resource: 'cpu' },
  { field: 'memory_request', label: 'Memory request', resource: 'memory' },
  { field: 'memory_limit', label: 'Memory limit', resource: 'memory' },
]

const BINARY: ReadonlyArray<[string, number]> = [
  ['Ti', 1024 ** 4],
  ['Gi', 1024 ** 3],
  ['Mi', 1024 ** 2],
  ['Ki', 1024],
]

const MEMORY_UNIT: Record<string, number> = {
  '': 1,
  k: 1e3,
  M: 1e6,
  G: 1e9,
  T: 1e12,
  ...Object.fromEntries(BINARY),
}

/** Below this a number was almost certainly typed without its unit. */
const SMALLEST_MEMORY = 1024 ** 2

function cpuText(millicores: number): string {
  if (millicores <= 0) return ''
  return millicores % 1000 === 0 ? String(millicores / 1000) : `${millicores}m`
}

/** Exact, never rounded: a prefill that differs from what the container holds
    would be sent as a change nobody asked for. */
function memoryText(bytes: number): string {
  if (bytes <= 0) return ''
  const unit = BINARY.find(([, size]) => bytes % size === 0)
  return unit ? `${bytes / unit[1]}${unit[0]}` : String(bytes)
}

/** A container that does not exist yet declares nothing. */
export const EMPTY_RESOURCES: ResizeForm = {
  cpu_request: '',
  cpu_limit: '',
  memory_request: '',
  memory_limit: '',
}

export function resizeForm(container: PodContainer): ResizeForm {
  return {
    cpu_request: cpuText(container.cpu_request_millicores),
    cpu_limit: cpuText(container.cpu_limit_millicores),
    memory_request: memoryText(container.memory_request_bytes),
    memory_limit: memoryText(container.memory_limit_bytes),
  }
}

/** amount reads a quantity as millicores or bytes, or null when it is not one. */
export function amount(resource: 'cpu' | 'memory', text: string): number | null {
  const parts = /^(\d+(?:\.\d+)?)([A-Za-z]*)$/.exec(text.trim())
  if (!parts) return null
  const value = Number(parts[1])
  if (resource === 'cpu') {
    if (parts[2] !== '' && parts[2] !== 'm') return null
    return parts[2] === 'm' ? value : value * 1000
  }
  const unit = Object.hasOwn(MEMORY_UNIT, parts[2]) ? MEMORY_UNIT[parts[2]] : undefined
  return unit === undefined ? null : value * unit
}

/** What is wrong with each field, by name; empty when the form can be sent. */
export function resizeErrors(was: ResizeForm, now: ResizeForm): Partial<ResizeForm> {
  const errors: Partial<ResizeForm> = {}
  for (const { field, resource } of RESIZE_FIELDS) {
    const text = now[field].trim()
    if (text === '') {
      if (was[field] !== '') errors[field] = 'Cannot be removed from a running pod.'
      continue
    }
    const value = amount(resource, text)
    if (value === null || value <= 0) {
      errors[field] = resource === 'cpu' ? 'Write it as 250m or 1.' : 'Write it as 256Mi or 2Gi.'
    } else if (resource === 'memory' && value < SMALLEST_MEMORY) {
      errors[field] = 'Add a unit, such as Mi or Gi.'
    }
  }
  for (const resource of ['cpu', 'memory'] as const) {
    const request = amount(resource, now[`${resource}_request`])
    const limit = amount(resource, now[`${resource}_limit`])
    if (request !== null && limit !== null && request > limit) {
      errors[`${resource}_limit`] ??= 'Must be at least the request.'
    }
  }
  return errors
}

/** Only the values that are a different amount, so `1` over `1000m` is no change. */
export function resizeChanges(was: ResizeForm, now: ResizeForm): Partial<ResizeForm> {
  const changes: Partial<ResizeForm> = {}
  for (const { field, resource } of RESIZE_FIELDS) {
    const text = now[field].trim()
    if (text !== '' && amount(resource, text) !== amount(resource, was[field])) changes[field] = text
  }
  return changes
}

/** The resources this change restarts the container for, off its own policy. */
export function resizeRestarts(container: PodContainer, changes: Partial<ResizeForm>): string[] {
  return (container.resize_restarts ?? []).filter((resource) =>
    RESIZE_FIELDS.some((entry) => entry.resource === resource && changes[entry.field] !== undefined),
  )
}
