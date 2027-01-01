import { useState } from 'react'
import { Link } from 'react-router'
import { errorMessage, fetchMergeImpact } from '../api/client'
import type { MergeImpactPage, MergeImpactRow } from '../api/types'
import { queryKey, useCachedQuery } from '../lib/query'
import { useAuth } from '../state/auth-context'
import { Button, Notice, Sheet } from './primitives'

const PAGE = 50

/**
 * Who reaches less now that a grant counts only where it was given. Drawn for
 * administrators, and only while there is somebody to name. `revision` moves
 * when a grant was changed on the page, which is what shortens the list.
 */
export function MergeImpactNotice({ revision = 0 }: { revision?: number }) {
  const { user } = useAuth()
  const [open, setOpen] = useState(false)
  const first = useCachedQuery(
    user?.role === 'admin' ? queryKey('merge-impact', revision) : null,
    () => fetchMergeImpact({ limit: PAGE, offset: 0 }),
  )

  if (first.error && !first.data) {
    return (
      <Notice tone="warn">
        Could not check whose access changed: {errorMessage(first.error, 'the server did not answer')}
      </Notice>
    )
  }
  if (!first.data || first.data.total === 0) return null

  return (
    <>
      <Notice tone="warn">
        <span className="flex flex-wrap items-center gap-x-3 gap-y-2">
          <span className="min-w-0 flex-1 basis-60">
            Some people have less access now. Each grant counts only in the namespaces it was given for.
          </span>
          <Button type="button" size="sm" onClick={() => setOpen(true)}>
            Show who
          </Button>
        </span>
      </Notice>
      {open ? <MergeImpactSheet first={first.data} onClose={() => setOpen(false)} /> : null}
    </>
  )
}

function MergeImpactSheet({ first, onClose }: { first: MergeImpactPage; onClose: () => void }) {
  const [more, setMore] = useState<MergeImpactRow[]>([])
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const rows = [...first.rows, ...more]

  async function loadMore() {
    setLoading(true)
    setError(null)
    try {
      const next = await fetchMergeImpact({ limit: PAGE, offset: rows.length })
      setMore((current) => [...current, ...next.rows])
    } catch (err) {
      setError(errorMessage(err, 'Could not read the rest of the list.'))
    } finally {
      setLoading(false)
    }
  }

  return (
    <Sheet beside width="lg" title="Who has less access" onClose={onClose}>
      <ul className="divide-y divide-line-soft">
        {rows.map((row) => (
          <li
            key={`${row.user_id}/${row.cluster_id}/${row.namespace}`}
            className="flex flex-col gap-0.5 py-2.5"
          >
            <span className="flex min-w-0 flex-wrap items-baseline gap-x-2">
              <Link
                to={`/admin/users/${row.user_id}`}
                className="font-data text-body font-medium text-accent hover:underline"
              >
                {row.username}
              </Link>
              <span className="font-data text-body text-fg">{row.cluster}</span>
            </span>
            <span className="text-meta text-muted">
              <span className="font-data">{row.namespace || 'every other namespace'}</span>: was{' '}
              {row.role_before}, now {row.role_after || 'no access'}
            </span>
          </li>
        ))}
      </ul>
      {error ? <Notice tone="error">{error}</Notice> : null}
      {rows.length < first.total ? (
        <div className="flex flex-wrap items-center gap-3">
          <Button type="button" onClick={() => void loadMore()} disabled={loading}>
            {loading ? 'Loading…' : 'Show more'}
          </Button>
          <span className="text-meta text-muted">
            {rows.length} of {first.total}
          </span>
        </div>
      ) : null}
    </Sheet>
  )
}
