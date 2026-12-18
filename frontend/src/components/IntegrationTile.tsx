import type { ReactNode } from 'react'
import { CircleCheck } from 'lucide-react'
import type { LucideIcon } from 'lucide-react'
import type { Tone } from '../lib/status'
import { Pill } from './primitives'

/**
 * IntegrationTile is one thing a cluster is wired to: a series backend, a
 * console, a scanner, the curation of its sidebar.
 *
 * A wired tile is its glyph, its name, what it is, and its actions along the
 * foot. An unwired one says "Not connected" and offers the one button that
 * changes that. Neither says what the thing would be for: somebody connecting a
 * metrics backend knows, and everybody else is reading past it.
 */
export function IntegrationTile({
  icon: Icon,
  title,
  meta,
  state,
  wired,
  connect,
  children,
  link,
  actions,
}: {
  icon: LucideIcon
  title: string
  /** Under the name, quieter: a provider, a project. */
  meta?: ReactNode
  /** The state, top right. */
  state?: ReactNode
  /** Whether there is anything here yet. */
  wired: boolean
  /** The way to connect it, for somebody who may. */
  connect?: ReactNode
  /** What is wrong, where something is. */
  children?: ReactNode
  /** Bottom left: the way out to the thing itself. */
  link?: ReactNode
  /** Bottom right: what can be done to it here. */
  actions?: ReactNode
}) {
  return (
    <article
      className={`flex min-h-36 min-w-0 flex-col rounded-card border border-line p-4 ${
        wired ? 'bg-linear-to-b from-raised/60 to-surface shadow-deck' : 'bg-surface'
      }`}
    >
      <header className="flex items-center gap-3">
        <span
          aria-hidden="true"
          className={`grid size-9 shrink-0 place-items-center rounded-full border border-line-soft bg-surface ${
            wired ? 'text-fg shadow-deck' : 'text-faint'
          }`}
        >
          <Icon className="size-4" />
        </span>
        <div className="min-w-0 flex-1">
          <h3 className="truncate text-body font-semibold text-fg">{title}</h3>
          {meta ? <div className="truncate text-meta text-muted">{meta}</div> : null}
        </div>
        {state ? <span className="flex shrink-0">{state}</span> : null}
      </header>

      {wired ? null : (
        <div className="flex flex-1 flex-col items-center justify-center gap-2 pt-2">
          <p className="text-body text-muted">Not connected</p>
          {connect}
        </div>
      )}

      {children ? <div className="mt-3 min-w-0 text-meta">{children}</div> : null}

      {link || actions ? (
        <footer className="mt-auto flex min-h-8 items-center gap-2 pt-3">
          <span className="min-w-0 flex-1">{link}</span>
          {actions ? <span className="flex shrink-0 items-center gap-1">{actions}</span> : null}
        </footer>
      ) : null}
    </article>
  )
}

/**
 * The state of a wired tile. Working is a tick, because it is the answer nobody
 * needs to read; anything else is a word.
 */
export function TileState({ tone, label, title }: { tone: Tone; label: string; title?: string }) {
  if (tone !== 'ok') {
    return (
      <Pill tone={tone} title={title}>
        {label}
      </Pill>
    )
  }
  return (
    <span role="img" aria-label={label} title={title ?? label} className="text-ok">
      <CircleCheck aria-hidden="true" className="size-4.5" />
    </span>
  )
}

/** The grid a set of tiles sits in: one column on a phone, three on a desk. */
export const INTEGRATION_GRID = 'grid gap-3 sm:grid-cols-2 xl:grid-cols-4'

/** IntegrationGroup is one set of tiles under its own heading. */
export function IntegrationGroup({
  title,
  actions,
  children,
}: {
  title: string
  actions?: ReactNode
  children: ReactNode
}) {
  return (
    <section aria-label={title} className="flex flex-col gap-3">
      <header className="flex min-h-8 flex-wrap items-center justify-between gap-3">
        <h2 className="text-heading text-fg">{title}</h2>
        {actions}
      </header>
      {children}
    </section>
  )
}
