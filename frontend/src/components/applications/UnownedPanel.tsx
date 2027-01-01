import { useState } from 'react'
import type { Cluster } from '../../api/types'
import { describeTarget, objectValue } from '../../lib/applications'
import { EmptyState, Panel, Pill } from '../primitives'
import { CandidateFinder, IncompleteNotice } from './CandidateFinder'
import type { Found } from './CandidateFinder'

/** What runs in a namespace and belongs to no application, so nobody reaches it through one. */
export function UnownedPanel({ clusters }: { clusters: Cluster[] }) {
  const [found, setFound] = useState<Found | null>(null)
  const rows = found
    ? [
        ...found.candidates.releases
          .filter((release) => !release.application)
          .map((release) => ({ kind: 'helm_release' as const, value: release.name })),
        ...found.candidates.objects.map((object) => ({
          kind: 'object' as const,
          value: objectValue(object),
        })),
      ].map((target) => ({ ...target, ...describeTarget(target) }))
    : []

  return (
    <Panel title="Not in an application" bodyClassName="flex flex-col gap-4 p-5">
      <CandidateFinder clusters={clusters} onFound={setFound} />
      {found ? (
        <>
          <IncompleteNotice candidates={found.candidates} />
          {rows.length > 0 ? (
            <ul
              aria-label={`Not in an application: ${found.namespace} on ${found.cluster.name}`}
              className="rounded-card border border-line-soft"
            >
              {rows.map((row) => (
                <li
                  key={`${row.kind} ${row.value}`}
                  className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line-soft px-4 py-2.5 last:border-0"
                >
                  <span className="min-w-0 flex-1 font-data text-body text-fg [overflow-wrap:anywhere]">
                    {row.name}
                  </span>
                  <Pill tone="idle" dot={false}>
                    {row.type}
                  </Pill>
                </li>
              ))}
            </ul>
          ) : found.candidates.incomplete ? null : (
            <EmptyState
              title={`Everything in ${found.namespace} on ${found.cluster.name} belongs to an application`}
            />
          )}
        </>
      ) : null}
    </Panel>
  )
}
