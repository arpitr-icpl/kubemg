import type { Cluster, ClusterHealth, HealthState } from '../api/types'
import type { Tone } from './status'

/*
 * Reading one cluster's health answer. The rule the page is built on: what was
 * not read is "unknown" and looks it. It is never folded into "nothing wrong".
 */

/** One half of a cluster's line, as it is drawn. */
export interface HealthReading {
  tone: Tone
  text: string
  /** Why it is unknown, or what else belongs beside the answer. */
  note?: string
}

const plural = (count: number, one: string, many: string) => `${count} ${count === 1 ? one : many}`

export function volumeReading({ volumes }: ClusterHealth): HealthReading {
  if (volumes.state === 'unknown') return { tone: 'idle', text: 'Unknown', note: volumes.reason }
  const silent = volumes.bound === null ? 0 : Math.max(0, volumes.bound - volumes.reporting)
  const note = silent > 0 ? `${silent} of ${volumes.bound} bound claims report no usage` : undefined
  if (volumes.state === 'problem') {
    return {
      tone: volumes.critical > 0 ? 'bad' : 'warn',
      text: `${plural(volumes.over, 'volume', 'volumes')} filling up`,
      note,
    }
  }
  return { tone: 'ok', text: 'None filling up', note }
}

export function alertReading({ alerts }: ClusterHealth): HealthReading {
  if (alerts.state === 'unknown') return { tone: 'idle', text: 'Unknown', note: alerts.reason }
  const aside = [
    alerts.info > 0 ? `${alerts.info} info` : '',
    alerts.muted > 0 ? `${alerts.muted} muted` : '',
  ].filter(Boolean)
  const note = aside.length > 0 ? aside.join(', ') : undefined
  if (alerts.state === 'problem') {
    const parts = [
      alerts.critical > 0 ? `${alerts.critical} critical` : '',
      alerts.warning > 0 ? `${alerts.warning} warning` : '',
    ].filter(Boolean)
    return { tone: alerts.critical > 0 ? 'bad' : 'warn', text: parts.join(', '), note }
  }
  return { tone: 'ok', text: 'None firing', note }
}

/**
 * What a whole cluster amounts to. One half with a problem is a problem; short
 * of that, one half unknown is unknown, whatever the other half says.
 */
export function clusterHealthState(
  answer: PromiseSettledResult<ClusterHealth> | undefined,
): HealthState | 'reading' {
  if (!answer) return 'reading'
  if (answer.status === 'rejected') return 'unknown'
  const halves = [answer.value.volumes.state, answer.value.alerts.state]
  if (halves.includes('problem')) return 'problem'
  return halves.every((state) => state === 'clear') ? 'clear' : 'unknown'
}

const ORDER = { problem: 0, unknown: 1, reading: 2, clear: 3 }

/** What asks for somebody first, and the fleet's own order within that. */
export function byNeed(
  clusters: readonly Cluster[],
  answers: Record<number, PromiseSettledResult<ClusterHealth>>,
): Cluster[] {
  return clusters.toSorted(
    (a, b) => ORDER[clusterHealthState(answers[a.id])] - ORDER[clusterHealthState(answers[b.id])],
  )
}
