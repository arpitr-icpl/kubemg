/*
 * How wide a page's body is. There are two answers and one rule, decided from
 * the address rather than by each page, so moving between two pages of the same
 * kind never moves the content's edges:
 *
 *   - **wide** inside a cluster, where the page is a list of what runs there and
 *     its columns are what is short of room;
 *   - **centred** (1440px) for everything else: the fleet, Administration and
 *     its settings, your own pages, and a cluster's own dashboard and
 *     integrations, which are tiles and forms rather than lists.
 */
export type PageWidth = 'wide' | 'centred'

const CLUSTER_PAGE = /^\/clusters\/\d+\/([^/]+)/

/** A cluster's pages that are about the installation, not what runs on it. */
const CLUSTER_CENTRED = new Set(['dashboard', 'summary', 'integrations'])

export function pageWidth(pathname: string): PageWidth {
  const page = CLUSTER_PAGE.exec(pathname)?.[1]
  return page !== undefined && !CLUSTER_CENTRED.has(page) ? 'wide' : 'centred'
}

/** The body's column. The footer takes it too, so the two share their edges. */
export const PAGE_COLUMN: Record<PageWidth, string> = {
  wide: 'mx-auto min-w-0',
  centred: 'mx-auto min-w-0 max-w-[1440px]',
}
