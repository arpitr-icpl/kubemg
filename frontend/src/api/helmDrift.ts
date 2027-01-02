import type { HelmRelease } from './types'

/**
 * Where a cluster differs from what a Helm release installed. The server
 * compares and decides; nothing here turns `unknown` into anything else.
 */

/** `unknown` means something could not be read, and is never "no drift". */
export type DriftStatus = 'in_sync' | 'extra' | 'drifted' | 'unknown'

/** What the next upgrade with the same chart and values does to a field. */
export type UpgradeEffect =
  | 'overwrites'
  | 'restores'
  | 'leaves'
  | 'removes'
  | 'conflicts'
  | 'refused'
  | 'depends'

export interface DriftField {
  path: string
  change: 'changed' | 'missing' | 'extra'
  declared?: string
  live?: string
  /** The values are withheld because they may hold a credential. */
  hidden?: boolean
  /** The tool the API server recorded as the last writer. Never a person. */
  by?: string
  at?: string
  upgrade: UpgradeEffect
  /** Why this difference is not counted as drift. Absent when it is. */
  expected?: string
}

export interface DriftObject {
  api_version: string
  kind: string
  namespace?: string
  name: string
  status: DriftStatus
  /** The release declares it and the cluster does not have it. */
  absent?: boolean
  reason?: string
  fields: DriftField[]
  truncated?: boolean
}

export interface DriftCounts {
  objects: number
  in_sync: number
  extra: number
  drifted: number
  unknown: number
  changed_fields: number
  missing_fields: number
  extra_fields: number
  expected_fields: number
}

export interface HelmDrift {
  release: HelmRelease
  /** Zero when no revision ever succeeded. */
  compared_revision: number
  status: DriftStatus
  counts: DriftCounts
  objects: DriftObject[]
  notices: string[]
  checked_at: string
}

/** The server leaves an empty list out; the panel always gets one. */
export function completeHelmDrift(answer: HelmDrift): HelmDrift {
  return {
    ...answer,
    notices: answer.notices ?? [],
    objects: (answer.objects ?? []).map((object) => ({ ...object, fields: object.fields ?? [] })),
  }
}

export function countOf(n: number, one: string, many = `${one}s`): string {
  return `${n} ${n === 1 ? one : many}`
}

/** What the next upgrade does to one field, as a sentence of a few words. */
export const UPGRADE_WORDS: Record<UpgradeEffect, string> = {
  overwrites: 'The next upgrade overwrites it',
  restores: 'The next upgrade puts it back',
  leaves: 'The next upgrade leaves it',
  removes: 'The next upgrade removes it',
  conflicts: 'The next upgrade stops here with a conflict',
  refused: 'Cannot be changed back: the next upgrade fails here',
  depends: 'An upgrade from KubeMG overwrites it; the helm command may not',
}

/** The one line a release's check is summed up in. */
export function driftSentence(drift: HelmDrift): string {
  const { counts } = drift
  const unread = counts.unknown ? ` ${countOf(counts.unknown, 'object')} could not be checked.` : ''
  switch (drift.status) {
    case 'drifted':
      return `${countOf(counts.drifted, 'object differs', 'objects differ')} from what revision ${drift.compared_revision} installed.${unread}`
    case 'extra':
      return 'Everything the chart set is still in place. Something was added that the chart does not manage.'
    case 'in_sync':
      return counts.objects === 0
        ? `Revision ${drift.compared_revision} installed no objects.`
        : `${counts.objects === 1 ? 'The 1 object matches' : `All ${counts.objects} objects match`} what revision ${drift.compared_revision} installed.`
    default:
      return counts.objects === 0
        ? 'Drift is unknown for this release.'
        : `Drift is unknown: ${countOf(counts.unknown, 'object')} of ${counts.objects} could not be checked. Nothing the chart set has changed in the rest.`
  }
}
