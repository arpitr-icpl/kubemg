import { fetchObservability } from '../api/client'
import type { DatasourceKind, ObservabilitySource } from '../api/types'
import { queryKey, useCachedQuery } from './query'

/** Whether a cluster has a datasource of one kind: not yet known, yes, or no. */
export type SourceState = 'loading' | 'on' | 'off'

export function sourceState(
  sources: ObservabilitySource[] | undefined,
  kind: DatasourceKind,
  failed: boolean,
): SourceState {
  if (sources) return sources.some((source) => source.kind === kind && source.enabled) ? 'on' : 'off'
  // Not knowing is not the same as there being none: the read itself answers.
  return failed ? 'on' : 'loading'
}

/**
 * Whether there is a datasource to ask, read before asking it.
 *
 * A query sent to a source nobody registered comes back 404, and every one of
 * those is a refused row in the audit trail and a frame that flashes before it
 * says nothing is connected. The registration is one cached read shared by the
 * whole cluster, and readable by anyone granted it.
 */
export function useSource(clusterId: number, kind: DatasourceKind): SourceState {
  const query = useCachedQuery(queryKey('observability', clusterId), () => fetchObservability(clusterId))
  return sourceState(query.data?.sources, kind, query.error !== null)
}
