import { useState } from 'react'
import { Link } from 'react-router'
import { ChevronDown, ChevronRight, CircleCheck, CircleHelp, RefreshCw, TriangleAlert } from 'lucide-react'
import { errorMessage, fetchClusterHealth } from '../api/client'
import type { Cluster, ClusterHealth } from '../api/types'
import { AppShell } from '../components/AppShell'
import { Age, Button, EmptyState, EnvironmentDot, Notice, Pill, StatTile, Table, Td, Th } from '../components/primitives'
import { DOCS } from '../lib/docs'
import { alertReading, byNeed, clusterHealthState, volumeReading } from '../lib/fleetHealth'
import type { HealthReading } from '../lib/fleetHealth'
import { clusterHref, clusterPageHref, namespaceQuery, resourceHref } from '../lib/navigation'
import { useFleetRead } from '../lib/useFleetRead'
import { useClusters } from '../state/clusters-context'

/**
 * Which cluster has a volume filling up or an alert firing, in one page.
 *
 * Every cluster is asked once when the page opens and answers for itself, so one
 * that is slow or away holds nobody up. The rows move into order of need only
 * when all have answered: a list that reorders under the pointer is worse than
 * one that is briefly unsorted.
 */
export function FleetHealth() {
  const { clusters, loading, error } = useClusters()
  const { answers, reading, refresh } = useFleetRead(clusters, fetchClusterHealth)
  const states = clusters.map((cluster) => clusterHealthState(answers[cluster.id]))
  const count = (state: string) => states.filter((entry) => entry === state).length
  const shown = reading ? clusters : byNeed(clusters, answers)

  return (
    <AppShell
      title="Fleet health"
      docs={DOCS.pages.fleetHealth}
      actions={
        <Button onClick={refresh} disabled={reading || clusters.length === 0}>
          <RefreshCw aria-hidden="true" className="size-4" />
          {reading && clusters.length > 0 ? 'Reading…' : 'Refresh'}
        </Button>
      }
    >
      <div className="flex flex-col gap-4">
        {error ? <Notice tone="error">{error}</Notice> : null}
        {clusters.length === 0 ? (
          loading || error ? null : <EmptyState title="No clusters to show" />
        ) : (
          <>
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
              <StatTile
                icon={TriangleAlert}
                label="Need attention"
                value={count('problem')}
                tone={count('problem') > 0 ? 'warn' : 'neutral'}
              />
              <StatTile icon={CircleHelp} label="Unknown" value={count('unknown')} />
              <StatTile icon={CircleCheck} label="Clear" value={count('clear')} />
            </div>
            <section className="card overflow-hidden">
              <Table>
                <thead>
                  <tr>
                    <Th className="w-[28%]">Cluster</Th>
                    <Th className="w-[36%]">Volumes</Th>
                    <Th className="w-[36%]">Alerts</Th>
                  </tr>
                </thead>
                {shown.map((cluster) => (
                  <ClusterLines key={cluster.id} cluster={cluster} answer={answers[cluster.id]} />
                ))}
              </Table>
            </section>
          </>
        )}
      </div>
    </AppShell>
  )
}

function ClusterLines({
  cluster,
  answer,
}: {
  cluster: Cluster
  answer: PromiseSettledResult<ClusterHealth> | undefined
}) {
  const [open, setOpen] = useState(false)
  const health = answer?.status === 'fulfilled' ? answer.value : null
  const named = health !== null && health.volumes.items.length + health.alerts.items.length > 0
  const Chevron = open ? ChevronDown : ChevronRight

  return (
    <tbody>
      <tr className="border-t border-line-soft align-top">
        <Td>
          <span className="flex min-w-0 items-center gap-2">
            {named ? (
              <button
                type="button"
                aria-expanded={open}
                aria-label={`What is wrong on ${cluster.name}`}
                onClick={() => setOpen((current) => !current)}
                className="-ml-1 grid size-6 shrink-0 cursor-pointer place-items-center rounded-control text-muted hover:bg-raised hover:text-fg"
              >
                <Chevron aria-hidden="true" className="size-4" />
              </button>
            ) : null}
            <EnvironmentDot environment={cluster.environment} />
            <Link to={clusterHref(cluster)} className="truncate font-data text-body text-fg hover:text-accent">
              {cluster.name}
            </Link>
          </span>
          {health?.scoped ? <span className="mt-1 block text-meta text-faint">Your namespaces only</span> : null}
        </Td>
        {health ? (
          <>
            <Reading reading={volumeReading(health)} />
            <Reading reading={alertReading(health)} />
          </>
        ) : (
          <td colSpan={2} className="px-5 py-3">
            {answer?.status === 'rejected' ? (
              <State
                reading={{
                  tone: 'idle',
                  text: 'Unknown',
                  note: errorMessage(answer.reason, 'The cluster could not be read.'),
                }}
              />
            ) : (
              <span className="text-meta text-faint">Reading…</span>
            )}
          </td>
        )}
      </tr>
      {open && health && named ? <Details cluster={cluster} health={health} /> : null}
    </tbody>
  )
}

function Reading({ reading }: { reading: HealthReading }) {
  return (
    <Td>
      <State reading={reading} />
    </Td>
  )
}

function State({ reading }: { reading: HealthReading }) {
  return (
    <>
      <Pill tone={reading.tone}>{reading.text}</Pill>
      {reading.note ? (
        <span className="mt-1 block text-meta text-muted [overflow-wrap:anywhere]">{reading.note}</span>
      ) : null}
    </>
  )
}

/** The worst of what was counted, each linked to where it can be acted on. */
function Details({ cluster, health }: { cluster: Cluster; health: ClusterHealth }) {
  const { volumes, alerts } = health
  const moreVolumes = volumes.over - volumes.items.length
  const moreAlerts = alerts.critical + alerts.warning - alerts.items.length
  return (
    <tr className="bg-sunken align-top">
      <td />
      <Td>
        <ul className="flex flex-col gap-1.5">
          {volumes.items.map((claim) => (
            <li key={`${claim.namespace}/${claim.name}`} className="text-body">
              <Link
                to={resourceHref(cluster.id, 'persistentvolumeclaims', namespaceQuery(claim.namespace))}
                className="font-data text-fg [overflow-wrap:anywhere] hover:text-accent hover:underline"
              >
                {claim.namespace}/{claim.name}
              </Link>{' '}
              <span className={claim.critical ? 'text-danger' : 'text-warn'}>
                {claim.used_percent}% of {claim.of}
              </span>
            </li>
          ))}
          {moreVolumes > 0 ? <li className="text-meta text-faint">{moreVolumes} more</li> : null}
        </ul>
      </Td>
      <Td>
        <ul className="flex flex-col gap-1.5">
          {alerts.items.map((alert, index) => (
            <li key={`${alert.name} ${alert.namespace ?? ''} ${index}`} className="text-body">
              <span className={alert.severity === 'critical' ? 'text-danger' : 'text-warn'}>{alert.name}</span>{' '}
              <span className="text-meta text-muted">
                {alert.namespace ? `${alert.namespace} · ` : ''}
                <Age iso={alert.starts_at} />
              </span>
            </li>
          ))}
          {moreAlerts > 0 ? <li className="text-meta text-faint">{moreAlerts} more</li> : null}
          {alerts.items.length > 0 ? (
            <li>
              <Link to={clusterPageHref(cluster.id, 'alerts')} className="text-body text-accent hover:underline">
                Open alerts
              </Link>
            </li>
          ) : null}
        </ul>
      </Td>
    </tr>
  )
}
