/*
 * The fleet page an administrator arrives at.
 *
 * The developer's body beside this one is a launcher: which clusters can I
 * open, with what role, in which namespaces. Every column here is the other
 * thing — the fleet *as an installation*. Node counts, agent versions, when a
 * cluster was last probed and how much of it is in use are facts somebody has
 * to act on, and the person who can act on them is the one who registered the
 * cluster.
 *
 * Four things carry it, in the order an operator reads them.
 *
 *   1. **The slab.** The page opens on the fleet in one sentence, and on the
 *      queue when it has something in it. A landing page that reports state
 *      and asks for nothing is a page nobody opens twice, so the queue names
 *      what needs a decision — a tunnel that closed, a cluster registered but
 *      never dialled in, an access request waiting on an approval, an agent
 *      behind the rest of the fleet. On a fleet with nothing waiting the queue
 *      is *absent* rather than a list saying "all clear", and the slab says how
 *      the fleet is linked instead.
 *   2. **Four tiles of decisions.** Requests waiting, calls refused, kubeconfigs
 *      about to expire, agents behind, each a link onto what it counts (see
 *      `lib/fleetStrip.ts`).
 *   3. **A table, banded by environment.**
 *   4. **Beside it, each cluster's live use and what was just done.** The
 *      activity is the newest few records of the audit trail, one read when the
 *      page opens.
 *
 * The strip's counts are read by the page, once, when it opens — two counts
 * on existing routes, never a fan-out and never on the live tick. The capacity
 * fan-out runs for an administrator only, because the developer's body draws no
 * cluster capacity at all.
 */

import { Fragment, useEffect, useMemo, useRef, useState } from 'react'
import { Link } from 'react-router'
import { AlertTriangle, ChevronRight, Plus, Timer } from 'lucide-react'
import { errorMessage, fetchAudit, fetchNodeMetrics } from '../api/client'
import type { AuditPage, Cluster, Environment, NodeMetrics, UsageSummary } from '../api/types'
import { LinkStatus } from './LinkStatus'
import { FleetStrip } from './FleetStrip'
import { Age, EnvironmentDot, Table, Td, Th } from './primitives'
import { fanOut } from '../lib/fanOut'
import {
  activityLine,
  activityRefused,
  fleetLinkCounts,
  fleetQueue,
  isBehind,
  newestAgentVersion,
} from '../lib/fleet'
import type { QueueItem } from '../lib/fleet'
import { operatorFigures } from '../lib/fleetStrip'
import type { StripCounts } from '../lib/fleetStrip'
import { clusterHref } from '../lib/navigation'
import { queryKey, useCachedQuery } from '../lib/query'
import { LINK_LABEL, TONE_FILL, linkState } from '../lib/status'
import { formatCPU, formatMemory, usageTone } from '../lib/units'

/* Bands run prod first: the fleet is read top-down by how much a cluster matters. */
const BANDS: Array<{ environment: Environment; title: string }> = [
  { environment: 'prod', title: 'Production' },
  { environment: 'staging', title: 'Staging' },
  { environment: 'dev', title: 'Development' },
]

/*
 * Fleet capacity is a fan-out: every cluster's usage is a separate read down a
 * separate tunnel. Every attached cluster is asked, a few at a time (see
 * `lib/fanOut.ts`), and once: a cluster joining or leaving while the page is open
 * does not send the others the same question again. Anything that is not an
 * attached agent cluster has nothing to answer with and is not asked.
 */
type CapacityReading =
  | { state: 'read'; usage: UsageSummary }
  /** The cluster answered that it serves no Metrics API. */
  | { state: 'unavailable' }
  | { state: 'failed'; reason: string }

type FleetCapacityState = {
  /** A cluster with no entry has not answered yet. */
  byCluster: Record<number, CapacityReading>
  reading: boolean
}

function capacityReading(result: PromiseSettledResult<NodeMetrics>): CapacityReading {
  if (result.status === 'rejected') {
    return { state: 'failed', reason: errorMessage(result.reason, 'The read failed.') }
  }
  return result.value.available
    ? { state: 'read', usage: result.value.summary }
    : { state: 'unavailable' }
}

function useFleetCapacity(clusters: Cluster[]): FleetCapacityState {
  const [byCluster, setByCluster] = useState<Record<number, CapacityReading>>({})
  const answered = useRef(new Set<number>())

  // A joined key so re-running depends on *which* clusters are attached rather
  // than on the array identity, which changes on every fleet reload.
  const key = clusters
    .filter((cluster) => cluster.agent_attached)
    .map((cluster) => cluster.id)
    .join(',')

  useEffect(() => {
    const attached = key === '' ? [] : key.split(',').map(Number)

    // A cluster that left is forgotten, so it is asked again when it returns.
    answered.current = new Set(attached.filter((id) => answered.current.has(id)))
    setByCluster((current) =>
      Object.fromEntries(attached.filter((id) => id in current).map((id) => [id, current[id]])),
    )

    const controller = new AbortController()
    void fanOut(
      attached.filter((id) => !answered.current.has(id)),
      fetchNodeMetrics,
      (id, result) => {
        answered.current.add(id)
        setByCluster((current) => ({ ...current, [id]: capacityReading(result) }))
      },
      controller.signal,
    )
    return () => controller.abort()
  }, [key])

  const reading = clusters.some((cluster) => cluster.agent_attached && !(cluster.id in byCluster))
  return { byCluster, reading }
}

/** A cluster's live use, when it has been read. */
function usageOf(reading: CapacityReading | undefined): UsageSummary | undefined {
  return reading?.state === 'read' ? reading.usage : undefined
}

/* ------------------------------------------------------------------- slab --- */

/*
 * The page's masthead. With something waiting it is the queue — each item a
 * link with its action as a lime pill. With nothing waiting the queue is not
 * drawn at all, and the slab says how the fleet is linked instead: the plate
 * is always there, the list on it only when it means something.
 */
function FleetSlab({ clusters, items }: { clusters: Cluster[]; items: QueueItem[] }) {
  const links = fleetLinkCounts(clusters)
  const linked = links.live + links.direct
  const waiting = items.length > 0

  const heading = waiting
    ? items.length === 1
      ? 'One thing is waiting on you'
      : `${items.length} things are waiting on you`
    : `${linked} of ${clusters.length} ${clusters.length === 1 ? 'cluster' : 'clusters'} linked`

  return (
    <section aria-labelledby="fleet-slab-heading" className="slab rounded-card px-5 py-6 sm:px-7">
      <h2
        id="fleet-slab-heading"
        className="text-figure text-slab-text sm:text-display"
      >
        {heading}
      </h2>
      {waiting ? (
        <ul className="mt-4 flex flex-col gap-1">
          {items.map((item) => (
            <li key={item.key}>
              <Link
                to={item.to}
                className="group grid grid-cols-[18px_minmax(0,1fr)_auto] items-center gap-x-3.5 gap-y-1 rounded-control px-2 py-2 transition-colors duration-300 hover:bg-slab-text/10 sm:grid-cols-[18px_170px_minmax(0,1fr)_auto]"
              >
                {item.tone === 'bad' ? (
                  <AlertTriangle aria-hidden="true" className="size-4 shrink-0 text-slab-danger" />
                ) : (
                  <Timer aria-hidden="true" className="size-4 shrink-0 text-slab-warn" />
                )}
                <span className="truncate font-data text-body font-semibold text-slab-text">
                  {item.subject}
                </span>
                <span className="col-start-2 text-body text-slab-muted sm:col-start-3">
                  {item.detail}
                </span>
                <span className="col-start-2 inline-flex items-center gap-1.5 justify-self-start rounded-full bg-accent-fill px-3 py-1 text-body font-semibold text-on-accent sm:col-start-4 sm:justify-self-end">
                  {item.action}
                  <ChevronRight aria-hidden="true" className="size-3.5" />
                </span>
              </Link>
            </li>
          ))}
        </ul>
      ) : null}
    </section>
  )
}

/* --------------------------------------------------------------- capacity --- */

/* One track: its name and reading above, an 8px bar under, coloured by use. */
function CapacityBar({ label, percent, title }: { label: string; percent: number; title: string }) {
  const fill = Math.min(100, Math.max(0, percent))
  return (
    <div className="flex min-w-0 flex-col gap-1.5" title={title}>
      <span className="flex items-baseline justify-between gap-2 text-meta text-muted">
        <span>{label}</span>
        <span className="font-data font-semibold text-fg tabular-nums">{Math.round(percent)}%</span>
      </span>
      <span
        role="meter"
        aria-label={label}
        aria-valuenow={Math.round(percent)}
        aria-valuemin={0}
        aria-valuemax={100}
        aria-valuetext={title}
        className="block h-2 overflow-hidden rounded-full bg-raised"
      >
        <span
          className={`block h-full rounded-full ${TONE_FILL[usageTone(percent)]}`}
          style={{ width: `${fill}%` }}
        />
      </span>
    </div>
  )
}

/**
 * Each cluster's live use against what it has, one row per cluster; one with
 * no reading says why in its row instead of leaving a gap. A long fleet
 * scrolls inside the card, so Recent activity stays in reach below it.
 */
function FleetCapacity({
  clusters,
  capacity,
}: {
  clusters: Cluster[]
  capacity: FleetCapacityState
}) {
  return (
    <section className="card flex min-w-0 flex-col shadow-deck">
      <header className="flex flex-wrap items-start justify-between gap-3 px-5 pt-4 pb-2">
        <div className="min-w-0">
          <h3 className="text-heading text-fg">Capacity</h3>
        </div>
        {capacity.reading ? <span className="text-meta text-faint">Reading…</span> : null}
      </header>
      <ul
        aria-label="Capacity by cluster"
        tabIndex={0}
        className="flex max-h-[36rem] flex-col overflow-y-auto px-5 pb-3"
      >
        {clusters.map((cluster) => {
          const reading = capacity.byCluster[cluster.id]
          const usage = usageOf(reading)
          return (
            <li
              key={cluster.id}
              className="grid grid-cols-1 items-center gap-x-4 gap-y-2 border-b border-line-soft py-3 last:border-b-0 sm:grid-cols-[minmax(0,1.1fr)_minmax(0,1fr)_minmax(0,1fr)]"
            >
              <Link
                to={clusterHref(cluster)}
                className="flex min-w-0 items-center gap-2 font-data text-body text-fg hover:text-accent"
              >
                <EnvironmentDot environment={cluster.environment} />
                <span className="truncate">{cluster.name}</span>
              </Link>
              {usage ? (
                <>
                  <CapacityBar
                    label="CPU"
                    percent={usage.cpu_percent}
                    title={`${formatCPU(usage.cpu_millicores)} / ${formatCPU(usage.cpu_capacity_millicores)}`}
                  />
                  <CapacityBar
                    label="Memory"
                    percent={usage.memory_percent}
                    title={`${formatMemory(usage.memory_bytes)} / ${formatMemory(usage.memory_capacity_bytes)}`}
                  />
                </>
              ) : (
                <span className="sm:col-span-2">
                  <CapacityGap cluster={cluster} reading={reading} />
                </span>
              )}
            </li>
          )
        })}
      </ul>
    </section>
  )
}

/**
 * Why a cluster has no numbers. An unreachable one says so in its own words, a
 * read that failed is not mistaken for a missing add-on, and a cluster that
 * simply has no metrics-server is not a fault at all.
 */
function CapacityGap({
  cluster,
  reading,
}: {
  cluster: Cluster
  reading: CapacityReading | undefined
}) {
  if (cluster.status === 'unhealthy') {
    return <span className="text-meta text-danger">{cluster.status_message ?? 'Unreachable'}</span>
  }
  if (!cluster.agent_attached) return <span className="text-meta text-faint">Not connected</span>
  if (!reading) return <span className="text-meta text-faint">Reading…</span>
  if (reading.state === 'failed') {
    return (
      <span className="text-meta text-warn" title={reading.reason}>
        Could not be read
      </span>
    )
  }
  return <span className="text-meta text-faint">No metrics-server</span>
}

/* -------------------------------------------------------------- side column --- */

/** How many records the feed shows. A glance, not a trail. */
const ACTIVITY_SHOWN = 3

/*
 * The newest few records of the audit trail, read once when the page opens —
 * deliberately not on the live tick, the same rule as the strip's counts. A
 * read that fails says so in a line; it never costs the page anything else.
 */
function RecentActivity() {
  const query = useCachedQuery<AuditPage>(queryKey('fleet-activity', ACTIVITY_SHOWN), () =>
    fetchAudit({ limit: ACTIVITY_SHOWN }),
  )
  const events = query.data?.events ?? []

  return (
    <section className="card shadow-deck">
      <header className="flex items-start justify-between gap-3 px-5 pt-4 pb-1">
        <div>
          <h3 className="text-heading text-fg">Recent activity</h3>
        </div>
        <Link to="/admin/audit" className="text-body font-medium text-accent hover:underline">
          View all
        </Link>
      </header>
      {query.error ? (
        <p className="px-5 py-4 text-meta text-faint">Could not be read</p>
      ) : query.loading && events.length === 0 ? (
        <p className="px-5 py-4 text-meta text-faint">Loading…</p>
      ) : events.length === 0 ? (
        <p className="px-5 py-4 text-meta text-faint">No activity yet</p>
      ) : (
        <ul className="flex flex-col py-2">
          {events.map((event) => (
            <li
              key={event.id}
              className="grid grid-cols-[32px_minmax(0,1fr)_auto] items-center gap-x-3 px-5 py-2"
            >
              <span
                aria-hidden="true"
                className="row-span-2 grid size-8 place-items-center rounded-full bg-raised font-data text-meta font-semibold text-fg"
              >
                {event.username.slice(0, 2).toUpperCase()}
              </span>
              <span className="flex min-w-0 items-center gap-2">
                <span className="truncate font-data text-body font-medium text-fg">
                  {event.username}
                </span>
                {activityRefused(event) ? (
                  <span className="shrink-0 rounded-chip bg-danger-soft px-1.5 text-meta font-medium text-danger">
                    refused
                  </span>
                ) : null}
              </span>
              <span className="text-meta text-faint">
                <Age iso={event.at} />
              </span>
              <span
                className="col-span-2 col-start-2 truncate font-data text-meta text-muted"
                title={activityLine(event)}
              >
                {activityLine(event)}
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  )
}

/* ------------------------------------------------------------------ table --- */

function ClusterRow({
  cluster,
  usage,
  newestAgent,
}: {
  cluster: Cluster
  usage?: UsageSummary
  newestAgent: string | null
}) {
  const failing = cluster.status === 'unhealthy'
  const drifted = Boolean(
    cluster.agent_version && newestAgent && isBehind(cluster.agent_version, newestAgent),
  )

  return (
    <tr className="group border-t border-line-soft transition-colors hover:bg-raised/70">
      <Td className="py-3.5">
        <Link to={clusterHref(cluster)} className="flex min-w-0 items-center gap-2.5">
          <LinkStatus state={linkState(cluster)} variant="glyph" className="shrink-0" />
          <span className="flex min-w-0 flex-col gap-0.5">
            <span
              className={`truncate font-data text-body font-semibold ${
                failing ? 'text-danger' : 'text-fg'
              } group-hover:text-accent`}
            >
              {cluster.name}
            </span>
            <span
              className={`truncate text-meta ${failing ? 'text-danger' : 'text-faint'}`}
            >
              {LINK_LABEL[linkState(cluster)]}
            </span>
          </span>
        </Link>
      </Td>
      <Td className="py-3.5">
        <span className="flex flex-col gap-0.5">
          <span className="font-data text-body text-fg">
            {cluster.kubernetes_version ?? '-'}
          </span>
          {usage ? (
            <span className="text-meta text-faint">
              {usage.nodes} {usage.nodes === 1 ? 'node' : 'nodes'}
            </span>
          ) : null}
        </span>
      </Td>
      <Td
        className={`hidden py-3.5 font-data text-meta md:table-cell ${
          drifted ? 'text-warn' : 'text-muted'
        }`}
        title={drifted ? `behind ${newestAgent} running elsewhere in the fleet` : undefined}
      >
        {cluster.agent_version ?? '-'}
      </Td>
      <Td className="py-3.5 font-data text-meta text-muted">
        <Age iso={cluster.status === 'pending' ? undefined : cluster.last_checked_at} />
      </Td>
    </tr>
  )
}

function FleetTable({
  clusters,
  capacity,
  newestAgent,
}: {
  clusters: Cluster[]
  capacity: FleetCapacityState
  newestAgent: string | null
}) {
  return (
    <section className="min-w-0 overflow-hidden rounded-card border border-line bg-surface shadow-deck">
      <header className="flex flex-wrap items-start justify-between gap-3 px-5 pt-4 pb-3">
        <div>
          <h3 className="text-heading text-fg">Clusters</h3>
        </div>
        <Link
          to="/admin/clusters/new"
          className="inline-flex h-9 items-center gap-2 rounded-control border border-line bg-surface px-3.5 text-body font-medium text-fg transition-colors duration-300 hover:border-faint/60 hover:bg-raised"
        >
          <Plus aria-hidden="true" className="size-4" />
          Register
        </Link>
      </header>
      <Table>
        <thead>
          <tr>
            <Th className="w-[40%]">Cluster</Th>
            <Th className="w-[22%]">Kubernetes</Th>
            <Th className="hidden w-[18%] md:table-cell">Agent</Th>
            <Th className="w-[20%]">Checked</Th>
          </tr>
        </thead>
        <tbody>
          {BANDS.map(({ environment, title }) => {
            const band = clusters.filter((cluster) => cluster.environment === environment)
            if (band.length === 0) return null
            const failing = band.filter((cluster) => cluster.status === 'unhealthy').length

            return (
              <Fragment key={environment}>
                <tr className="border-t border-line-soft bg-sunken">
                  <td colSpan={4} className="px-4 py-1.5">
                    <div className="flex items-center gap-2.5">
                      <span className="label text-fg">{title}</span>
                      <span className="ml-auto text-meta text-faint">
                        {band.length} {band.length === 1 ? 'cluster' : 'clusters'}
                        {failing > 0 ? (
                          <span className="text-danger"> · {failing} failing</span>
                        ) : null}
                      </span>
                    </div>
                  </td>
                </tr>
                {band.map((cluster) => (
                  <ClusterRow
                    key={cluster.id}
                    cluster={cluster}
                    usage={usageOf(capacity.byCluster[cluster.id])}
                    newestAgent={newestAgent}
                  />
                ))}
              </Fragment>
            )
          })}
        </tbody>
      </Table>
    </section>
  )
}

/* ------------------------------------------------------------------- body --- */

export function FleetOperatorBody({
  clusters,
  counts,
}: {
  clusters: Cluster[]
  /** The strip's counts, read once by the page. See lib/fleetStrip.ts. */
  counts: StripCounts
}) {
  const capacity = useFleetCapacity(clusters)
  // The queue names what it can; a count it could not read adds no row.
  const pending = counts.pending ?? 0
  const queue = useMemo(() => fleetQueue(clusters, pending), [clusters, pending])
  const newestAgent = useMemo(() => newestAgentVersion(clusters), [clusters])

  const figures = useMemo(() => operatorFigures(counts, clusters), [counts, clusters])

  return (
    <>
      <FleetSlab clusters={clusters} items={queue} />
      <FleetStrip figures={figures} className="grid grid-cols-2 gap-4 xl:grid-cols-4" />
      <div className="grid grid-cols-1 items-start gap-4 xl:grid-cols-[minmax(0,1.7fr)_minmax(0,1fr)]">
        <FleetTable clusters={clusters} capacity={capacity} newestAgent={newestAgent} />
        <div className="flex min-w-0 flex-col gap-4">
          <FleetCapacity clusters={clusters} capacity={capacity} />
          <RecentActivity />
        </div>
      </div>
    </>
  )
}
