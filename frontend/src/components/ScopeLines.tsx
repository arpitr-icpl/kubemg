import { Timer } from 'lucide-react'
import { accessScopes, scopePlace } from '../lib/access'
import type { Granted } from '../lib/access'
import { Age, Pill } from './primitives'

/** What a person holds on one cluster, one line per grant and never joined. */
export function ScopeLines({ access }: { access: Granted }) {
  const scopes = accessScopes(access)
  if (scopes.length === 0) return <span className="text-meta text-muted">No access now</span>
  return (
    <ul className="flex min-w-0 flex-col gap-1">
      {scopes.map((scope, i) => (
        <li
          key={`${scope.role}/${scope.namespaces.join()}/${scope.source}/${i}`}
          className="flex min-w-0 flex-wrap items-center gap-2"
        >
          <Pill tone={scope.role === 'cluster-admin' ? 'warn' : 'idle'}>{scope.role}</Pill>
          <span className="min-w-0 text-meta break-words text-muted">{scopePlace(scope)}</span>
          {/* The one source with no grant behind it to say so. */}
          {scope.source === 'admin' ? (
            <span className="text-meta text-muted">as an administrator</span>
          ) : null}
          {scope.expires_at ? (
            <Pill tone="warn" icon={<Timer className="size-3" />}>
              ends <Age iso={scope.expires_at} />
            </Pill>
          ) : null}
        </li>
      ))}
    </ul>
  )
}
