import { useParams } from 'react-router'
import { AppShell } from '../components/AppShell'
import { ConsolesPanel } from '../components/ConsolesPanel'
import { CrdVisibilityPanel } from '../components/CrdVisibilityPanel'
import { DatasourcePanel } from '../components/DatasourcePanel'
import { EmptyState } from '../components/primitives'
import { VulnScanningPanel } from '../components/VulnScanningPanel'
import { DOCS } from '../lib/docs'
import { useAuth } from '../state/auth-context'
import { useClusters } from '../state/clusters-context'

/*
 * What one cluster is wired to: where its history and alerts are read from, the
 * other consoles it is operated from (links, never embeds), the scanner its
 * vulnerability alerts read, and what its Explore sidebar offers.
 *
 * It is a page of its own because every surface that says "Not connected" needs
 * somewhere to send the reader, and a card halfway down the dashboard was not a
 * place anybody could be sent to. Anyone granted the cluster reads it; the
 * server decides who may change it, and the last two sets are an
 * administrator's.
 */
export function ClusterIntegrations() {
  const { id } = useParams<{ id: string }>()
  const { user } = useAuth()
  const { clusters, loading } = useClusters()
  const cluster = clusters.find((entry) => entry.id === Number(id))
  // The scanner's reports and the CRD list are read through the agent.
  const curates = user?.role === 'admin' && cluster?.connection_mode === 'agent'

  return (
    <AppShell title="Integrations" docs={DOCS.pages.integrations}>
      {cluster ? (
        <div key={cluster.id} className="flex flex-col gap-8">
          <DatasourcePanel cluster={cluster} />
          <ConsolesPanel cluster={cluster}>
            {curates ? <VulnScanningPanel cluster={cluster} /> : null}
          </ConsolesPanel>
          {curates ? <CrdVisibilityPanel cluster={cluster} /> : null}
        </div>
      ) : loading ? null : (
        <div className="card">
          <EmptyState title="That cluster is not registered" />
        </div>
      )}
    </AppShell>
  )
}
