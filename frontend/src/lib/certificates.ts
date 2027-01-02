import type { CertificateState, Cluster, ClusterCertificates } from '../api/types'
import type { Tone } from './status'

/*
 * Reading one cluster's certificates. The rule the page is built on: what was
 * not read, or only read in part, is never folded into "nothing expiring".
 */

/** How each state is worded and drawn, worst first. */
export const CERTIFICATE_STATES: Record<
  Exclude<CertificateState, 'fine'>,
  { label: string; tone: Tone; problem: boolean }
> = {
  expired: { label: 'Expired', tone: 'bad', problem: true },
  renewal_late: { label: 'Renewal late', tone: 'bad', problem: true },
  not_ready: { label: 'Not ready', tone: 'warn', problem: true },
  expiring: { label: 'Expiring soon', tone: 'warn', problem: true },
  renews: { label: 'Renews by itself', tone: 'idle', problem: false },
}

const PROBLEMS = (['expired', 'renewal_late', 'not_ready', 'expiring'] as const).map((state) => ({
  state,
  ...CERTIFICATE_STATES[state],
}))

export type CertificatesVerdict = 'problem' | 'clear' | 'none' | 'unknown' | 'reading'

export function certificatesVerdict(
  answer: PromiseSettledResult<ClusterCertificates> | undefined,
): CertificatesVerdict {
  if (!answer) return 'reading'
  if (answer.status === 'rejected' || !answer.value.available) return 'unknown'
  const { counts, truncated, total } = answer.value
  if (PROBLEMS.some(({ state }) => (counts[state] ?? 0) > 0)) return 'problem'
  // Nothing wrong in the part that was read says nothing about the rest.
  if (truncated) return 'unknown'
  return total === 0 ? 'none' : 'clear'
}

/** The problems as a sentence: "1 expired, 2 not ready". */
export function problemSummary({ counts }: ClusterCertificates): string {
  return PROBLEMS.filter(({ state }) => (counts[state] ?? 0) > 0)
    .map(({ state, label }) => `${counts[state]} ${label.toLowerCase()}`)
    .join(', ')
}

export function summaryTone({ counts }: ClusterCertificates): Tone {
  return (counts.expired ?? 0) + (counts.renewal_late ?? 0) > 0 ? 'bad' : 'warn'
}

const ORDER: Record<CertificatesVerdict, number> = { problem: 0, unknown: 1, reading: 2, clear: 3, none: 4 }

/** What asks for somebody first, and the fleet's own order within that. */
export function byNeed(
  clusters: readonly Cluster[],
  answers: Record<number, PromiseSettledResult<ClusterCertificates>>,
): Cluster[] {
  return clusters.toSorted(
    (a, b) => ORDER[certificatesVerdict(answers[a.id])] - ORDER[certificatesVerdict(answers[b.id])],
  )
}

const MINUTE = 60_000
const HOUR = 60 * MINUTE
const DAY = 24 * HOUR

/** When something happens, in the unit that decides anything: "in 12 days". */
export function whenText(iso: string, now = Date.now()): string {
  const away = new Date(iso).getTime() - now
  const size = Math.abs(away)
  const [count, unit] =
    size >= DAY
      ? [Math.floor(size / DAY), 'day']
      : size >= HOUR
        ? [Math.floor(size / HOUR), 'hour']
        : [Math.max(1, Math.floor(size / MINUTE)), 'minute']
  const text = `${count} ${unit}${count === 1 ? '' : 's'}`
  return away >= 0 ? `in ${text}` : `${text} ago`
}
