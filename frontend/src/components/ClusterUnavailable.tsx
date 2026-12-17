import { EmptyState, LinkButton } from './primitives'
import { clusterPageHref } from '../lib/navigation'
import type { Cluster } from '../api/types'

/**
 * The body of a page whose address names a cluster it cannot read: one that is
 * registered with no tunnel open, or one this account does not hold. Explained
 * rather than redirected, with the one place to go next.
 */
export function ClusterUnavailable({ cluster }: { cluster: Cluster | null }) {
  return (
    <div className="card">
      {cluster ? (
        <EmptyState
          title={`${cluster.name} is not connected`}
          action={<LinkButton to={clusterPageHref(cluster.id, 'dashboard')}>Open cluster</LinkButton>}
        />
      ) : (
        <EmptyState title="Cluster not found" action={<LinkButton to="/">All clusters</LinkButton>} />
      )}
    </div>
  )
}
