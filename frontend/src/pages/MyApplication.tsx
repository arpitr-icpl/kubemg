import { useState } from 'react'
import type { ReactNode } from 'react'
import { useParams } from 'react-router'
import { ScrollText } from 'lucide-react'
import {
  errorMessage,
  fetchMyApplicationPods,
  fetchMyApplicationWorkloads,
  fetchMyApplications,
} from '../api/client'
import type {
  ApplicationPod,
  ApplicationWorkload,
  MyApplication as Application,
  MyApplicationCluster,
} from '../api/types'
import { AppShell } from '../components/AppShell'
import { ApplicationLogSheet } from '../components/applications/ApplicationLogSheet'
import { LiveChip } from '../components/LiveRefresh'
import {
  Age,
  Button,
  EmptyState,
  EnvironmentTag,
  LinkButton,
  Notice,
  Pill,
  Tabs,
} from '../components/primitives'
import { LEVEL_LABEL, containersReady, podHealth } from '../lib/applications'
import { APPLICATIONS_HOME } from '../lib/navigation'
import { queryKey, useCachedQuery } from '../lib/query'
import type { CachedQuery } from '../lib/query'
import { podStateWord, podTone } from '../lib/status'
import type { Tone } from '../lib/status'
import { formatInstant, relativeAge } from '../lib/time'
import { useUrlText } from '../lib/urlState'

const PARENT = { label: 'My applications', to: APPLICATIONS_HOME }

/** One application on one cluster: its pods, their logs and, for a Viewer, its workloads. */
export function MyApplication() {
  const params = useParams<{ id: string; cluster: string }>()
  const applicationId = Number(params.id)
  const clusterId = Number(params.cluster)
  const mine = useCachedQuery('my-applications', fetchMyApplications, { live: true })

  const application = mine.data?.find((entry) => entry.id === applicationId)
  const cluster = application?.clusters.find((entry) => entry.cluster_id === clusterId)

  if (application && cluster) {
    return (
      <Opened
        key={`${applicationId}-${clusterId}`}
        application={application}
        cluster={cluster}
      />
    )
  }

  return (
    <AppShell title="Application" parent={PARENT}>
      {mine.error ? (
        <Failed query={mine} fallback="Could not load your applications." />
      ) : mine.data ? (
        <div className="card">
          <EmptyState
            title="Application not found"
            action={<LinkButton to={APPLICATIONS_HOME}>My applications</LinkButton>}
          >
            It does not exist, or your access has ended.
          </EmptyState>
        </div>
      ) : (
        <p className="text-body text-muted">Loading…</p>
      )}
    </AppShell>
  )
}

type View = 'pods' | 'workloads'

function Opened({
  application,
  cluster,
}: {
  application: Application
  cluster: MyApplicationCluster
}) {
  const viewer = cluster.level === 'viewer'
  const [asked, setView] = useUrlText('view', 'pods')
  const view: View = viewer && asked === 'workloads' ? 'workloads' : 'pods'
  const key = (what: View) =>
    cluster.connected && view === what
      ? queryKey('my-application', application.id, cluster.cluster_id, what)
      : null

  const pods = useCachedQuery(
    key('pods'),
    () => fetchMyApplicationPods(application.id, cluster.cluster_id),
    { live: true },
  )
  const workloads = useCachedQuery(
    key('workloads'),
    () => fetchMyApplicationWorkloads(application.id, cluster.cluster_id),
    { live: true },
  )
  const open = view === 'pods' ? pods : workloads

  return (
    <AppShell
      title={application.name}
      parent={PARENT}
      actions={
        cluster.connected ? <LiveChip stale={open.stale} updatedAt={open.updatedAt} /> : null
      }
    >
      <div className="flex min-w-0 flex-col gap-4">
        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-2 text-body">
          <span className="min-w-0 truncate font-data text-fg">{cluster.cluster_name}</span>
          <EnvironmentTag environment={cluster.environment} />
          <Pill tone="idle" dot={false}>
            {LEVEL_LABEL[cluster.level]}
          </Pill>
          {cluster.expires_at ? (
            <span className="text-meta text-muted" title={formatInstant(cluster.expires_at)}>
              Access ends {relativeAge(cluster.expires_at)}
            </span>
          ) : null}
        </div>

        {!cluster.connected ? (
          <div className="card">
            <EmptyState title={`${cluster.cluster_name} is not connected`}>
              Pods and logs return when it reconnects.
            </EmptyState>
          </div>
        ) : (
          <>
            {open.stale ? (
              <Notice tone="warn">This list is old. The last update failed.</Notice>
            ) : null}
            <section className="card min-w-0 overflow-hidden">
              {viewer ? (
                <div className="border-b border-line-soft px-3 pt-1">
                  <Tabs<View>
                    ariaLabel="What to show"
                    value={view}
                    onChange={setView}
                    options={[
                      { value: 'pods', label: 'Pods' },
                      { value: 'workloads', label: 'Workloads' },
                    ]}
                  />
                </div>
              ) : null}
              {view === 'pods' ? (
                <PodList application={application} cluster={cluster} query={pods} />
              ) : (
                <WorkloadList cluster={cluster} query={workloads} />
              )}
            </section>
          </>
        )}
      </div>
    </AppShell>
  )
}

/** A read that failed: the server's reason, and the way to ask again. */
function Failed({ query, fallback }: { query: CachedQuery<unknown>; fallback: string }) {
  return (
    <Notice tone="error">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span>{errorMessage(query.error, fallback)}</span>
        <Button size="sm" onClick={() => void query.refresh()}>
          Try again
        </Button>
      </div>
    </Notice>
  )
}

const ROW =
  'defer-row flex flex-wrap items-center gap-x-4 gap-y-2 border-b border-line-soft px-5 py-3 last:border-0'
const NAME = 'block font-data text-body font-semibold text-fg [overflow-wrap:anywhere]'

function PodList({
  application,
  cluster,
  query,
}: {
  application: Application
  cluster: MyApplicationCluster
  query: CachedQuery<Awaited<ReturnType<typeof fetchMyApplicationPods>>>
}) {
  const [opened, setOpened] = useState<ApplicationPod | null>(null)
  const pods = query.data?.items ?? []
  // The newest reading of it, or the one it was opened from once it is gone.
  const reading =
    opened &&
    (pods.find((pod) => pod.name === opened.name && pod.namespace === opened.namespace) ?? opened)

  return (
    <>
      {query.error ? (
        <div className="p-4">
          <Failed query={query} fallback="Could not read the pods." />
        </div>
      ) : !query.data ? (
        <p className="px-5 py-4 text-body text-muted">Loading…</p>
      ) : (
        <>
          {query.data.partial ? (
            <div className="p-4">
              <Notice tone="warn">Not every pod could be read. This list is short.</Notice>
            </div>
          ) : pods.length === 0 ? (
            <EmptyState title="No pods are running" />
          ) : null}
          <ul aria-label="Pods">
            {pods.map((pod) => (
              <PodRow
                key={`${pod.namespace}/${pod.name}`}
                pod={pod}
                showNamespace={cluster.namespaces.length > 1}
                onLogs={() => setOpened(pod)}
              />
            ))}
          </ul>
        </>
      )}

      {reading ? (
        <ApplicationLogSheet
          application={application}
          cluster={cluster}
          pod={reading}
          onClose={() => setOpened(null)}
        />
      ) : null}
    </>
  )
}

function PodRow({
  pod,
  showNamespace,
  onLogs,
}: {
  pod: ApplicationPod
  showNamespace: boolean
  onLogs: () => void
}) {
  const health = podHealth(pod)
  const { ready, total } = containersReady(pod)
  const restarts = pod.containers.reduce((sum, container) => sum + container.restarts, 0)
  return (
    <li className={ROW}>
      <div className="min-w-0 flex-[1_1_16rem]">
        <span className={NAME}>{pod.name}</span>
        <Facts>
          {pod.workload}
          {showNamespace ? pod.namespace : null}
          {`${ready} of ${total} containers ready`}
          {restarts > 0 ? `${restarts} ${restarts === 1 ? 'restart' : 'restarts'}` : null}
          <>
            Created <Age iso={pod.created_at} />
          </>
        </Facts>
      </div>
      <Pill tone={podTone(health)}>{podStateWord(health)}</Pill>
      <Button size="sm" onClick={onLogs} disabled={pod.containers.length === 0}>
        <ScrollText aria-hidden="true" className="size-3.5" />
        Logs{' '}
        <span className="sr-only">of {pod.name}</span>
      </Button>
    </li>
  )
}

function WorkloadList({
  cluster,
  query,
}: {
  cluster: MyApplicationCluster
  query: CachedQuery<ApplicationWorkload[]>
}) {
  if (query.error) {
    return (
      <div className="p-4">
        <Failed query={query} fallback="Could not read the workloads." />
      </div>
    )
  }
  if (!query.data) return <p className="px-5 py-4 text-body text-muted">Loading…</p>
  if (query.data.length === 0) return <EmptyState title="No workloads" />
  return (
    <ul aria-label="Workloads">
      {query.data.map((workload) => {
        const state = workloadState(workload)
        return (
          <li key={`${workload.kind}/${workload.namespace}/${workload.name}`} className={ROW}>
            <div className="min-w-0 flex-[1_1_16rem]">
              <span className={NAME}>{workload.name}</span>
              <Facts>
                {workload.kind}
                {cluster.namespaces.length > 1 ? workload.namespace : null}
                <>
                  Created <Age iso={workload.created_at} />
                </>
              </Facts>
              {(workload.images ?? []).map((image) => (
                <span
                  key={image}
                  className="mt-0.5 block font-data text-meta text-muted [overflow-wrap:anywhere]"
                >
                  {image}
                </span>
              ))}
            </div>
            <Pill tone={state.tone}>{state.text}</Pill>
          </li>
        )
      })}
    </ul>
  )
}

/** A kind that counts no replicas has no reading, which is not none ready. */
function workloadState({ desired, ready }: ApplicationWorkload): { tone: Tone; text: string } {
  if (typeof desired !== 'number' || typeof ready !== 'number') {
    return { tone: 'idle', text: 'No ready count' }
  }
  if (desired === 0) return { tone: 'idle', text: 'Scaled to 0' }
  return {
    tone: ready >= desired ? 'ok' : ready === 0 ? 'bad' : 'warn',
    text: `${ready} of ${desired} ready`,
  }
}

/** The secondary facts of a row on one wrapping line, with what is absent left out. */
function Facts({ children }: { children: ReactNode[] }) {
  return (
    <span className="mt-0.5 flex flex-wrap gap-x-3 text-meta text-muted">
      {children.map((fact, i) => (fact ? <span key={i}>{fact}</span> : null))}
    </span>
  )
}
