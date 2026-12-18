import type { ReactNode } from 'react'
import { Plus } from 'lucide-react'

import type { Cluster } from '../api/types'
import { useSource } from '../lib/useSource'
import { Button, EmptyState, Panel } from './primitives'

/**
 * Where a metrics reading would be, on a cluster with no metrics datasource. It
 * keeps the reading's own title: "not connected" under no heading does not say
 * what is missing.
 */
export function MetricsMissing({
  title,
  note,
  onConfigure,
}: {
  title: string
  note?: string
  onConfigure?: () => void
}) {
  return (
    <Panel title={title}>
      <EmptyState
        title="Metrics are not connected"
        action={
          onConfigure ? (
            <Button type="button" onClick={onConfigure}>
              Connect
              <Plus aria-hidden="true" className="size-4" />
            </Button>
          ) : undefined
        }
      >
        {note}
      </EmptyState>
    </Panel>
  )
}

/** The CPU and memory charts side by side, or one answer in their place. */
export function MetricsPair({
  cluster,
  onConfigure,
  children,
}: {
  cluster: Cluster
  onConfigure?: () => void
  children: ReactNode
}) {
  if (useSource(cluster.id, 'metrics') === 'off')
    return <MetricsMissing title="CPU and memory history" onConfigure={onConfigure} />
  return <div className="grid gap-4 xl:grid-cols-2">{children}</div>
}
