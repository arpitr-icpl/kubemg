import { Notice } from './primitives'

/** How many names are drawn before the rest wait behind a disclosure. */
const NAMED = 8

/**
 * Says which namespaces an all-namespaces read had to leave out, so a partial
 * cluster is not presented as the whole one. The names are not always known.
 */
export function UnreadableNamespacesNotice({
  what,
  namespaces,
  reason,
}: {
  /** The plural being listed, as it opens the sentence: `Events`, `Secrets`. */
  what: string
  namespaces: readonly string[]
  reason?: string
}) {
  const rest = namespaces.slice(NAMED)
  return (
    <Notice tone="warn">
      <p className="break-words">
        {namespaces.length > 0
          ? `${what} in ${namespaces.slice(0, NAMED).join(', ')}${rest.length > 0 ? ` and ${rest.length} more` : ''} could not be read.`
          : `${what} in some namespaces could not be read.`}
      </p>
      {rest.length > 0 ? (
        <details className="mt-1 text-meta">
          <summary className="cursor-pointer">Show the other {rest.length}</summary>
          <p className="mt-1 break-words">{rest.join(', ')}</p>
        </details>
      ) : null}
      {reason ? <p className="mt-1 text-meta break-words">{reason}</p> : null}
    </Notice>
  )
}
