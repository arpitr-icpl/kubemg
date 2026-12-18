import type { ReactNode } from 'react'
import { Link, useLocation } from 'react-router'
import type { DocTarget } from '../lib/docs'
import { clusterIdFromPath, isAdminPath } from '../lib/navigation'
import { useClusters } from '../state/clusters-context'
import { ClusterSwitcher } from './ClusterSwitcher'
import { DocsIcon } from './DocsLink'
import { InfoTip } from './primitives'
import { TimeRangeControl } from './TimeRangeControl'

/**
 * AppShell is a page: its heading row and its body. The sidebar, the search bar
 * and the footer around it belong to `Deck`, which stays mounted from one page
 * to the next.
 */
export function AppShell({
  title,
  info,
  docs,
  parent,
  actions,
  timeRange = false,
  scope,
  scopeAction,
  children,
}: {
  title: string
  /** Only what changes how the page is read, in a sentence, behind an ⓘ. */
  info?: ReactNode
  /** The manual's page for this one, as an icon beside the title. */
  docs?: DocTarget
  /** Rendered ahead of the title as a breadcrumb, for pages nested under another. */
  parent?: { label: string; to: string }
  actions?: ReactNode
  /**
   * Whether this page reads a time range, which puts the console's one window
   * control in the header ahead of the page's own actions.
   *
   * It is a prop rather than something the shell infers because the alternative
   * — consumers registering themselves so the control appears when one mounts —
   * makes it flicker in and out as a drawer opens over a list. A page either is
   * scoped by a window or it is not, and it is the page that knows.
   */
  timeRange?: boolean
  /**
   * A scope control beside the time range — a *what*, not a *when*, over the
   * same read. Explore uses it for the namespace picker: a scope of exactly
   * the same class as the cluster and the window.
   */
  scope?: ReactNode
  /**
   * One link belonging to the scope control rather than to the page — drawn
   * beside it, not with the actions. Explore uses it for the way into the
   * namespace it is currently narrowed to: the scope names an object with a
   * page of its own, and the link belongs next to the thing it is about.
   */
  scopeAction?: ReactNode
  children: ReactNode
}) {
  const { clusters } = useClusters()
  const { pathname } = useLocation()
  const openClusterId = isAdminPath(pathname) ? null : clusterIdFromPath(pathname)
  const openCluster =
    openClusterId !== null ? clusters.find((entry) => entry.id === openClusterId) : undefined

  return (
    <>
      {/* The page's own heading row: where you are, and what this page is
          scoped by and offers. It scrolls with the page; only the search bar
          above it stays. */}
      <div className="mb-5 flex flex-wrap items-center justify-between gap-x-4 gap-y-3">
        <nav aria-label="Breadcrumb" className="flex min-w-0 flex-wrap items-center gap-2">
          {/* A cluster is a place, not a page below one — the switcher takes the
              slot the parent breadcrumb would have, and the view is named after
              it. The panel beside this already names the cluster and switches
              it; here only where there is no panel. */}
          {openCluster ? (
            <div className="flex min-w-0 items-center gap-2 lg:group-data-[panel=full]/deck:hidden">
              <ClusterSwitcher cluster={openCluster} />
              <span aria-hidden="true" className="text-faint">
                /
              </span>
            </div>
          ) : parent ? (
            <>
              <Link
                to={parent.to}
                className="shrink-0 text-body text-muted transition-colors hover:text-fg"
              >
                {parent.label}
              </Link>
              <span aria-hidden="true" className="text-faint">
                /
              </span>
            </>
          ) : null}
          <h1 className="min-w-0 truncate text-title text-fg">{title}</h1>
          {info ? <InfoTip tip={info} label={`About ${title}`} /> : null}
          {docs ? <DocsIcon to={docs} label={title} /> : null}
        </nav>

        {scope || scopeAction || timeRange || actions ? (
          <div className="flex flex-wrap items-center gap-2">
            {scope}
            {scopeAction}
            {timeRange ? <TimeRangeControl /> : null}
            {actions}
          </div>
        ) : null}
      </div>

      {children}
    </>
  )
}
