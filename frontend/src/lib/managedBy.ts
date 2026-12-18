import type { ManagedBy } from '../api/types'

/*
 * Saying, before a write, that something else writes this object too.
 *
 * The server reads who reconciles an object off its own tracking metadata (see
 * `managed_by` on the describe and on the list rows a selection acts on). This
 * module turns that into the sentence each write surface shows: what manages it,
 * what will happen to a change made here, and where a lasting change belongs.
 *
 * It is a notice, never a refusal — the autoscaler notice's rule: patching a
 * GitOps-managed object by hand during an incident is legitimate. What it
 * prevents is the write that succeeds, reports what it set, and is quietly
 * undone a minute later with nothing having said it would be.
 *
 * The words are per act because the consequence is. A delete under an operator
 * is recreated; an edit is overwritten; a rollout restart is the one change a
 * GitOps tool leaves alone — the annotation it writes is a field no manifest in
 * Git sets, so neither Argo CD's diff nor Flux's server-side apply touches it —
 * and only a controller that rewrites the whole pod template undoes it.
 */

/** The kinds of write a notice is worded for. Scale, suspend, an edited manifest
    and a rollback are all "a change to a field"; restart and delete are not. */
export type ManagedAct = 'change' | 'restart' | 'delete'

/** The managing object's name, qualified by its namespace when one is known. */
function qualified(managed: ManagedBy): string {
  return managed.namespace ? `${managed.namespace}/${managed.name}` : managed.name
}

/** What manages it, as a noun phrase: "the Argo CD application shop". */
export function managedByLabel(managed: ManagedBy): string {
  switch (managed.manager) {
    case 'controller':
      return `${managed.kind ?? 'controller'} ${managed.name}`
    case 'argocd':
      return `Argo CD application ${qualified(managed)}`
    case 'flux':
      return `Flux ${managed.kind ?? 'object'} ${qualified(managed)}`
    case 'helm':
      return `Helm release ${qualified(managed)}`
  }
}

function subject(managed: ManagedBy, label: string): string {
  const object = `This ${label}`
  switch (managed.manager) {
    case 'controller':
      return `${object} is controlled by ${managedByLabel(managed)}.`
    case 'helm':
      return `${object} belongs to ${managedByLabel(managed)}.`
    default:
      return `${object} is managed by ${managedByLabel(managed)}.`
  }
}

function consequence(managed: ManagedBy, act: ManagedAct): string | null {
  const helmRelease = managed.manager === 'flux' && managed.kind === 'HelmRelease'

  if (act === 'restart') {
    // Only a controller that rewrites the object from its own spec takes the
    // restart's annotation back off; see the file comment.
    return managed.manager === 'controller' ? 'It may roll the pods again.' : null
  }

  if (act === 'delete') {
    switch (managed.manager) {
      case 'controller':
        return 'It will recreate it.'
      case 'argocd':
        return 'It may recreate it.'
      case 'flux':
        if (helmRelease) return 'It may recreate it.'
        return managed.reverts ? 'It will recreate it.' : 'Reconciliation is off, so it stays deleted.'
      case 'helm':
        return 'An upgrade may recreate it.'
    }
  }

  switch (managed.manager) {
    case 'controller':
      return 'It will undo the change.'
    case 'argocd':
      return 'It may undo the change.'
    case 'flux':
      if (helmRelease) return 'It may undo the change.'
      return managed.reverts ? 'It will undo the change.' : 'Reconciliation is off, so the change stays.'
    case 'helm':
      return 'An upgrade may undo the change.'
  }
}

/**
 * managedNotice is the whole sentence for one object and one act, or null when
 * nothing manages it or the act is one its manager leaves alone. `label` is the
 * singular Kind, for "This Deployment …".
 */
export function managedNotice(
  managed: ManagedBy | undefined,
  label: string,
  act: ManagedAct,
): string | null {
  if (!managed) return null
  const rest = consequence(managed, act)
  return rest ? `${subject(managed, label)} ${rest}` : null
}

/** A certain revert is a warning; a possible one is information. */
export function managedTone(managed: ManagedBy): 'warn' | 'info' {
  return managed.reverts ? 'warn' : 'info'
}

/**
 * managedSelectionNotice is the one line a selection gets: how many of the
 * selected rows something else manages in a way the act runs into. The rows
 * themselves are marked individually, so this only says how many and why it
 * matters — a paragraph per row would bury the list it is about.
 */
export function managedSelectionNotice(
  rows: Array<{ managedBy?: ManagedBy; label: string }>,
  act: ManagedAct,
): { text: string; tone: 'warn' | 'info' } | null {
  const affected = rows.filter((row) => managedNotice(row.managedBy, row.label, act) !== null)
  if (affected.length === 0) return null

  // One row reads better as its own sentence than as "1 of 1".
  if (rows.length === 1) {
    const [row] = affected
    return {
      text: managedNotice(row.managedBy, row.label, act) as string,
      tone: managedTone(row.managedBy as ManagedBy),
    }
  }

  const count =
    affected.length === rows.length
      ? `All ${rows.length} of these`
      : `${affected.length} of the ${rows.length} selected`
  const outcome =
    act === 'delete'
      ? 'may be recreated by what manages them'
      : act === 'restart'
        ? 'may be rolled again by their owner'
        : 'may have this change undone by what manages them'
  return {
    text: `${count} ${outcome}.`,
    tone: affected.some((row) => row.managedBy?.reverts) ? 'warn' : 'info',
  }
}
