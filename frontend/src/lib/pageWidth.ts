import { clusterIdFromPath, currentClusterSlot } from './navigation'
import { RESOURCE_CATEGORIES } from './resources'

/*
 * How wide a page's body is. There are two answers and one rule, decided from
 * the address rather than by each page, so moving between two pages of the same
 * kind never moves the content's edges:
 *
 *   - **wide** for a cluster's resource lists, Workloads and everything under it
 *     in the sidebar: tables whose columns are what is short of room;
 *   - **centred** (1440px) for everything else, the sidebar's Cluster and
 *     Insights groups included.
 */
export type PageWidth = 'wide' | 'centred'

/** Nodes and Namespaces: lists, but rows of the sidebar's Cluster group. */
const CLUSTER_GROUP = new Set<string>(
  RESOURCE_CATEGORIES.find((category) => category.id === 'cluster')?.items.map((item) => item.key),
)

export function pageWidth(pathname: string): PageWidth {
  const id = clusterIdFromPath(pathname)
  if (id === null) return 'centred'
  const slot = currentClusterSlot(pathname, id)
  return slot.kind === 'resource' && !CLUSTER_GROUP.has(slot.key) ? 'wide' : 'centred'
}

/** The body's column. The footer takes it too, so the two share their edges. */
export const PAGE_COLUMN: Record<PageWidth, string> = {
  wide: 'mx-auto min-w-0',
  centred: 'mx-auto min-w-0 max-w-[1440px]',
}
