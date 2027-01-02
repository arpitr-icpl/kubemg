import { RefreshCw } from 'lucide-react'
import { errorMessage, fetchHelmDrift } from '../api/client'
import {
  countOf,
  driftSentence,
  UPGRADE_WORDS,
  type DriftField,
  type DriftObject,
  type DriftStatus,
} from '../api/helmDrift'
import type { Cluster, HelmRelease } from '../api/types'
import { queryKey, useCachedQuery } from '../lib/query'
import { Age, Button, Notice } from './primitives'

/*
 * Where the cluster differs from what this release installed, and what the next
 * upgrade does about it. Drift leads; what could not be checked and what is
 * known to be harmless are folded below it, always with their count, because
 * neither is the same as nothing.
 */

const LEAD_TONE: Record<DriftStatus, 'ok' | 'info' | 'warn'> = {
  in_sync: 'ok',
  extra: 'info',
  drifted: 'warn',
  unknown: 'warn',
}

export function HelmDriftPanel({
  cluster,
  release,
}: {
  cluster: Pick<Cluster, 'id'>
  release: Pick<HelmRelease, 'name' | 'namespace' | 'revision'>
}) {
  const state = useCachedQuery(
    queryKey('helm-drift', cluster.id, release.namespace, release.name, release.revision),
    () => fetchHelmDrift(cluster.id, release.name, release.namespace),
  )
  const drift = state.data
  const busy = state.loading || state.revalidating

  const objects = drift?.objects ?? []
  const counted = objects
    .filter((object) => object.status === 'drifted' || object.status === 'extra' || hasAdditions(object))
    .sort((a, b) => Number(b.status === 'drifted') - Number(a.status === 'drifted'))
  const unknown = objects.filter((object) => object.status === 'unknown')
  const expected = objects.filter(
    (object) => object.fields.some((field) => field.expected) || (object.absent && object.status === 'in_sync'),
  )

  return (
    <>
      <div className="flex flex-wrap items-center gap-2">
        {drift ? (
          <p className="text-meta text-muted">
            Checked <Age iso={drift.checked_at} />, with your own access to this cluster.
          </p>
        ) : null}
        <div className="ml-auto">
          <Button type="button" size="sm" onClick={() => void state.refresh()} disabled={busy}>
            <RefreshCw aria-hidden="true" className={`size-3.5 ${busy ? 'animate-spin' : ''}`} />
            Check again
          </Button>
        </div>
      </div>

      {state.error ? (
        <Notice tone="error">
          {errorMessage(state.error, 'Could not read this release from the cluster.')}
        </Notice>
      ) : null}
      {!drift && state.loading ? (
        <p className="text-body text-muted">Comparing the cluster with what this release installed…</p>
      ) : null}

      {drift ? (
        <>
          <Notice tone={LEAD_TONE[drift.status]}>{driftSentence(drift)}</Notice>
          {drift.notices.map((notice) => (
            <p key={notice} className="text-meta text-muted">
              {notice}
            </p>
          ))}

          {counted.map((object) => (
            <ObjectDrift key={keyOf(object)} object={object} />
          ))}

          {unknown.length ? (
            <Folded title={`${countOf(unknown.length, 'object')} could not be checked`}>
              {unknown.map((object) => (
                <li key={keyOf(object)} className="px-3 py-2">
                  <ObjectName object={object} />
                  <p className="mt-0.5 text-meta break-words text-muted">{object.reason}</p>
                </li>
              ))}
            </Folded>
          ) : null}

          {expected.length ? (
            <Folded title={`${countOf(expected.length, 'object')} with expected differences`}>
              {expected.map((object) => (
                <li key={keyOf(object)} className="px-3 py-2">
                  <ObjectName object={object} />
                  {object.absent ? <p className="mt-0.5 text-meta text-muted">{object.reason}</p> : null}
                  <ul className="mt-1 flex flex-col gap-2">
                    {object.fields
                      .filter((field) => field.expected)
                      .map((field, index) => (
                        <FieldDrift key={`${field.path}/${index}`} field={field} />
                      ))}
                  </ul>
                </li>
              ))}
            </Folded>
          ) : null}
        </>
      ) : null}
    </>
  )
}

function keyOf(object: DriftObject): string {
  return [object.api_version, object.kind, object.namespace, object.name].join('/')
}

function hasAdditions(object: DriftObject): boolean {
  return object.fields.some((field) => !field.expected)
}

function ObjectName({ object }: { object: DriftObject }) {
  return (
    <p className="text-body font-semibold break-words text-fg">
      {object.kind} <span className="font-data">{object.name}</span>
      {object.namespace ? <span className="font-normal text-muted"> in {object.namespace}</span> : null}
    </p>
  )
}

function ObjectDrift({ object }: { object: DriftObject }) {
  const fields = object.fields.filter((field) => !field.expected)
  return (
    <section
      aria-label={`${object.kind} ${object.name}`}
      className="flex flex-col gap-2 rounded-card border border-line-soft px-3.5 py-3"
    >
      <ObjectName object={object} />
      {object.absent ? (
        <p className="text-body text-fg">
          It is not in the cluster. <span className="text-muted">{UPGRADE_WORDS.restores}.</span>
        </p>
      ) : null}
      {fields.length ? (
        <ul className="flex flex-col gap-3">
          {fields.map((field, index) => (
            <FieldDrift key={`${field.path}/${index}`} field={field} />
          ))}
        </ul>
      ) : null}
      {object.change ? (
        <p className="text-meta text-muted">
          Last write through kubemg: <span className="font-data text-fg">{object.change.username}</span>,{' '}
          <span className="font-data">{object.change.verb}</span>, <Age iso={object.change.at} />.
        </p>
      ) : null}
      {object.truncated ? (
        <p className="text-meta text-muted">There are more differences than are listed here.</p>
      ) : null}
    </section>
  )
}

const CHANGE_WORDS: Record<DriftField['change'], string> = {
  changed: 'Changed',
  missing: 'Removed',
  extra: 'Added',
}

function FieldDrift({ field }: { field: DriftField }) {
  return (
    <li className="min-w-0">
      <p className="text-meta break-all text-fg">
        <span className="font-semibold">{CHANGE_WORDS[field.change]}</span>{' '}
        <span className="font-data">{field.path}</span>
      </p>
      {field.hidden ? (
        <p className="text-meta text-muted">The value may hold a credential, so it is not shown.</p>
      ) : (
        <dl className="grid grid-cols-[auto_1fr] gap-x-3 text-meta">
          {field.change !== 'extra' ? <Side label="Chart" value={field.declared} /> : null}
          {field.change !== 'missing' ? <Side label="Cluster" value={field.live} /> : null}
        </dl>
      )}
      <p className="text-meta text-muted">
        {field.expected ? `${field.expected} ` : ''}
        {!field.expected || field.upgrade === 'conflicts' ? `${UPGRADE_WORDS[field.upgrade]}.` : ''}
        {field.by ? (
          <>
            {' '}
            Last written by <span className="font-data">{field.by}</span>
            {field.at ? (
              <>
                {' '}
                <Age iso={field.at} />
              </>
            ) : null}
            .
          </>
        ) : null}
      </p>
    </li>
  )
}

function Side({ label, value }: { label: string; value?: string }) {
  return (
    <>
      <dt className="text-muted">{label}</dt>
      <dd className="min-w-0 font-data break-all text-fg">{value}</dd>
    </>
  )
}

function Folded({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <details className="rounded-control border border-line-soft">
      <summary className="cursor-pointer px-3 py-2 text-body font-semibold text-fg">{title}</summary>
      <ul className="flex flex-col divide-y divide-line-soft border-t border-line-soft">{children}</ul>
    </details>
  )
}
