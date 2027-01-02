import { useState } from 'react'
import { Link } from 'react-router'
import { CircleCheck, CircleHelp, RefreshCw, TriangleAlert } from 'lucide-react'
import { errorMessage, fetchFleetDrift } from '../api/client'
import { countOf, type DriftStatus, type FleetDriftRelease } from '../api/helmDrift'
import { AppShell } from '../components/AppShell'
import { HelmDriftPanel } from '../components/HelmDriftPanel'
import { Age, Button, EmptyState, Notice, Pill, Sheet, StatTile, Table, Td, Th } from '../components/primitives'
import { DOCS } from '../lib/docs'
import { queryKey, useCachedQuery } from '../lib/query'
import type { Tone } from '../lib/status'
import { useAuth } from '../state/auth-context'

/*
 * Which Helm releases differ from their cluster, across the fleet. It shows what
 * the background check last found and asks no cluster; opening a release checks
 * that one again, now, as the person looking.
 *
 * A cluster that was not read is listed with the reason, above the table it is
 * missing from, so that a short table never reads as a clean fleet.
 */

const RANK: Record<DriftStatus, number> = { drifted: 0, unknown: 1, extra: 2, in_sync: 3 }

const STATUS: Record<DriftStatus, { tone: Tone; label: string }> = {
  drifted: { tone: 'warn', label: 'Differs' },
  unknown: { tone: 'idle', label: 'Unknown' },
  extra: { tone: 'accent', label: 'Only additions' },
  in_sync: { tone: 'ok', label: 'Matches' },
}

export function FleetDrift() {
  const isAdmin = useAuth().user?.role === 'admin'
  const state = useCachedQuery(queryKey('fleet-helm-drift'), fetchFleetDrift)
  const [showMatching, setShowMatching] = useState(false)
  const [open, setOpen] = useState<FleetDriftRelease | null>(null)

  const fleet = state.data
  const busy = state.loading || state.revalidating
  const names = new Map(fleet?.clusters.map((cluster) => [cluster.id, cluster]))
  const releases = [...(fleet?.releases ?? [])].sort((a, b) => RANK[a.status] - RANK[b.status])
  const matching = releases.filter((release) => release.status === 'in_sync')
  const shown = showMatching ? releases : releases.filter((release) => release.status !== 'in_sync')
  const unread = fleet?.clusters.filter((cluster) => !cluster.current) ?? []
  const count = (status: DriftStatus) => releases.filter((release) => release.status === status).length

  return (
    <AppShell
      title="Helm drift"
      docs={DOCS.pages.helmDrift}
      actions={
        <Button onClick={() => void state.refresh()} disabled={busy}>
          <RefreshCw aria-hidden="true" className={`size-4 ${busy ? 'animate-spin' : ''}`} />
          Refresh
        </Button>
      }
    >
      <div className="flex flex-col gap-4">
        {state.error ? (
          <Notice tone="error">{errorMessage(state.error, 'Could not load the drift results.')}</Notice>
        ) : null}

        {fleet && fleet.check_hours === 0 ? (
          <Notice tone="info">
            The background check is off.{' '}
            {isAdmin ? (
              <Link to="/admin/settings/helm" className="text-accent hover:underline">
                Turn it on
              </Link>
            ) : (
              'An administrator can turn it on.'
            )}
          </Notice>
        ) : null}

        {fleet && fleet.check_hours > 0 ? (
          <>
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
              <StatTile
                icon={TriangleAlert}
                label="Releases that differ"
                value={count('drifted')}
                tone={count('drifted') > 0 ? 'warn' : 'neutral'}
              />
              <StatTile
                icon={CircleHelp}
                label="Unknown"
                value={count('unknown')}
                sub={unread.length ? `${countOf(unread.length, 'cluster')} not read` : undefined}
              />
              <StatTile icon={CircleCheck} label="Matching" value={matching.length + count('extra')} />
            </div>

            {unread.length ? (
              <details className="card" open={unread.length <= 5}>
                <summary className="cursor-pointer px-5 py-3 text-body font-semibold text-fg">
                  Drift is unknown on {countOf(unread.length, 'cluster')}
                </summary>
                <ul className="flex flex-col divide-y divide-line-soft border-t border-line-soft">
                  {unread.map((cluster) => (
                    <li key={cluster.id} className="px-5 py-2.5 text-body">
                      <span className="font-data text-fg">{cluster.name}</span>{' '}
                      <span className="text-muted">
                        {cluster.reason}
                        {cluster.checked_at ? (
                          <>
                            {' '}
                            Last checked <Age iso={cluster.checked_at} />.
                          </>
                        ) : null}
                      </span>
                    </li>
                  ))}
                </ul>
              </details>
            ) : null}
          </>
        ) : null}

        {fleet && (fleet.check_hours > 0 || releases.length > 0) ? (
          <section className="card overflow-hidden">
            {shown.length === 0 ? (
              <EmptyState title={releases.length ? 'No release that was checked differs' : 'No Helm release was found'} />
            ) : (
              <Table>
                <thead>
                  <tr>
                    <Th className="w-[30%]">Release</Th>
                    <Th className="hidden w-[20%] md:table-cell">Cluster</Th>
                    <Th className="w-[20%]">Result</Th>
                    <Th>What differs</Th>
                  </tr>
                </thead>
                <tbody>
                  {shown.map((release) => (
                    <ReleaseRow
                      key={`${release.cluster_id}/${release.namespace}/${release.name}`}
                      release={release}
                      cluster={names.get(release.cluster_id)?.name ?? ''}
                      onOpen={() => setOpen(release)}
                    />
                  ))}
                </tbody>
              </Table>
            )}
            {matching.length ? (
              <div className="border-t border-line-soft px-5 py-3">
                <Button size="sm" onClick={() => setShowMatching((current) => !current)}>
                  {showMatching ? 'Hide' : 'Show'} {countOf(matching.length, 'matching release')}
                </Button>
              </div>
            ) : null}
          </section>
        ) : null}
      </div>

      {open ? (
        <Sheet
          width="xl"
          title={
            <>
              Drift of <span className="font-data text-accent">{open.name}</span>
            </>
          }
          eyebrow={`${names.get(open.cluster_id)?.name ?? ''} / ${open.namespace}`}
          onClose={() => setOpen(null)}
        >
          <HelmDriftPanel cluster={{ id: open.cluster_id }} release={open} />
        </Sheet>
      ) : null}
    </AppShell>
  )
}

function ReleaseRow({
  release,
  cluster,
  onOpen,
}: {
  release: FleetDriftRelease
  cluster: string
  onOpen: () => void
}) {
  const status = STATUS[release.status]
  return (
    <tr className="border-t border-line-soft align-top">
      <Td>
        <button
          type="button"
          onClick={onOpen}
          className="max-w-full cursor-pointer text-left font-data text-body [overflow-wrap:anywhere] text-fg hover:text-accent hover:underline"
        >
          {release.name}
        </button>
        <span className="block text-meta [overflow-wrap:anywhere] text-muted">
          {release.namespace}
          <span className="md:hidden"> on {cluster}</span>
        </span>
      </Td>
      <Td className="hidden font-data [overflow-wrap:anywhere] text-muted md:table-cell">{cluster}</Td>
      <Td>
        <Pill tone={status.tone}>{status.label}</Pill>
        {release.last_status && release.last_status !== 'unknown' ? (
          <span className="mt-1 block text-meta text-muted">
            Last time: {STATUS[release.last_status].label.toLowerCase()}
          </span>
        ) : null}
      </Td>
      <Td>
        <span className="text-body [overflow-wrap:anywhere] text-fg">{whatDiffers(release)}</span>
        {release.unknown ? (
          <span className="block text-meta [overflow-wrap:anywhere] text-muted">
            {countOf(release.unknown, 'object')} of {release.objects} not read. {release.reason}
          </span>
        ) : release.reason ? (
          <span className="block text-meta [overflow-wrap:anywhere] text-muted">{release.reason}</span>
        ) : null}
      </Td>
    </tr>
  )
}

const NAMED = 3

function whatDiffers(release: FleetDriftRelease): string {
  if (release.drifted.length) {
    const more = release.drifted.length - NAMED
    return release.drifted.slice(0, NAMED).join(', ') + (more > 0 ? ` and ${more} more` : '')
  }
  return release.extra_fields ? countOf(release.extra_fields, 'addition') : ''
}
