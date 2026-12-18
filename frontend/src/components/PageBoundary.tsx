import { Component, Suspense } from 'react'
import type { ReactNode } from 'react'
import { SkeletonBlock, SkeletonText } from './SkeletonLoader'
import { Button, EmptyState } from './primitives'

/**
 * PageBoundary is what stands where a page will be, and where one could not be
 * opened.
 *
 * The router moves inside a transition, so the fallback is only seen on the
 * first page after a reload: between two pages the one on screen stays until the
 * next is ready to take its place.
 *
 * The other half is for a tab left open across an upgrade. The page it asks for
 * next belongs to a release that is no longer installed, so the file is gone and
 * only a reload finds the new one. It is offered rather than done: a reload also
 * closes a terminal open in the dock. `at` is the address, and moving on from a
 * page that failed clears the failure.
 */
export function PageBoundary({
  at,
  fallback = <PageFallback />,
  children,
}: {
  at: string
  fallback?: ReactNode
  children: ReactNode
}) {
  return (
    <FailedPage at={at}>
      <Suspense fallback={fallback}>{children}</Suspense>
    </FailedPage>
  )
}

function PageFallback() {
  return (
    <div aria-busy="true">
      <SkeletonBlock className="mb-5 h-7 w-40" />
      <div className="card p-5">
        <SkeletonText lines={6} />
      </div>
    </div>
  )
}

interface FailedState {
  failed: boolean
  at: string
}

class FailedPage extends Component<{ at: string; children: ReactNode }, FailedState> {
  state: FailedState = { failed: false, at: this.props.at }

  static getDerivedStateFromError(): Partial<FailedState> {
    return { failed: true }
  }

  static getDerivedStateFromProps(
    props: { at: string },
    state: FailedState,
  ): FailedState | null {
    return props.at === state.at ? null : { failed: false, at: props.at }
  }

  render() {
    if (!this.state.failed) return this.props.children
    return (
      <div className="card" role="alert">
        <EmptyState
          title="This page could not be opened"
          action={
            <Button type="button" variant="secondary" onClick={() => window.location.reload()}>
              Reload
            </Button>
          }
        >
          kubemg may have been upgraded since this tab was opened.
        </EmptyState>
      </div>
    )
  }
}
