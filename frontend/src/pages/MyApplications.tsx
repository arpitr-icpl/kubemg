import { Link } from 'react-router'
import { errorMessage, fetchMyApplications } from '../api/client'
import type { MyApplication, MyApplicationCluster } from '../api/types'
import { AppShell } from '../components/AppShell'
import { LiveChip } from '../components/LiveRefresh'
import { Button, EmptyState, EnvironmentTag, Notice, Pill } from '../components/primitives'
import { LEVEL_LABEL, clusterHealth } from '../lib/applications'
import { myApplicationHref } from '../lib/navigation'
import { useCachedQuery } from '../lib/query'
import { formatInstant, relativeAge } from '../lib/time'

/**
 * What somebody was given one application at a time: a card for each cluster it
 * runs on. It is the home page of a person who holds nothing else.
 */
export function MyApplications() {
  const { data, error, loading, stale, updatedAt, refresh } = useCachedQuery(
    'my-applications',
    fetchMyApplications,
    { live: true },
  )
  const cards = (data ?? []).flatMap((application) =>
    application.clusters.map((cluster) => ({ application, cluster })),
  )

  return (
    <AppShell
      title="My applications"
      actions={<LiveChip stale={stale} updatedAt={updatedAt} />}
    >
      <div className="flex min-w-0 flex-col gap-4">
        {error ? (
          <Notice tone="error">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span>{errorMessage(error, 'Could not load your applications.')}</span>
              <Button size="sm" onClick={() => void refresh()}>
                Try again
              </Button>
            </div>
          </Notice>
        ) : null}
        {stale ? (
          <Notice tone="warn">This page is out of date. The last update failed.</Notice>
        ) : null}
        {loading ? <p className="text-body text-muted">Loading…</p> : null}

        {data && cards.length === 0 ? (
          <div className="card">
            <EmptyState title="No applications yet">
              An administrator can give you access to one.
            </EmptyState>
          </div>
        ) : null}

        {cards.length > 0 ? (
          <ul className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
            {cards.map(({ application, cluster }) => (
              <li key={`${application.id}-${cluster.cluster_id}`} className="min-w-0">
                <ApplicationCard application={application} cluster={cluster} />
              </li>
            ))}
          </ul>
        ) : null}
      </div>
    </AppShell>
  )
}

function ApplicationCard({
  application,
  cluster,
}: {
  application: MyApplication
  cluster: MyApplicationCluster
}) {
  const health = clusterHealth(cluster)
  return (
    <article className="card group relative flex h-full flex-col gap-3 p-5 transition-colors duration-300 hover:border-faint/60">
      <div className="flex min-w-0 items-start justify-between gap-3">
        <h2 className="min-w-0 text-heading">
          {/* The link covers the card, so the whole of it opens. */}
          <Link
            to={myApplicationHref(application.id, cluster.cluster_id)}
            className="[overflow-wrap:anywhere] text-fg transition-colors group-hover:text-accent after:absolute after:inset-0 after:rounded-card"
          >
            {application.name}
            {' '}
            <span className="sr-only">on {cluster.cluster_name}</span>
          </Link>
        </h2>
        {/* A long name wraps; the level is never what gets cut. */}
        <span className="flex shrink-0">
          <Pill tone="idle" dot={false}>
            {LEVEL_LABEL[cluster.level]}
          </Pill>
        </span>
      </div>

      {application.description ? (
        <p className="line-clamp-2 text-body text-muted">{application.description}</p>
      ) : null}

      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <span className="min-w-0 truncate font-data text-body text-fg">{cluster.cluster_name}</span>
        <EnvironmentTag environment={cluster.environment} />
      </div>

      <div className="mt-auto flex flex-wrap items-center gap-x-3 gap-y-1.5">
        <Pill tone={health.tone}>{health.text}</Pill>
        {cluster.expires_at ? (
          <span className="text-meta text-muted" title={formatInstant(cluster.expires_at)}>
            Access ends {relativeAge(cluster.expires_at)}
          </span>
        ) : null}
      </div>
    </article>
  )
}
