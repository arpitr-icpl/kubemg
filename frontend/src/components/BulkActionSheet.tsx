import { useEffect, useRef, useState } from 'react'
import {
  Ban,
  Check,
  CircleCheck,
  Loader2,
  Pause,
  Play,
  RotateCcw,
  Trash2,
  X,
  Zap,
} from 'lucide-react'
import {
  deleteResourceObject,
  errorMessage,
  restartWorkload,
  runCronJob,
  setNodeSchedulable,
  suspendWorkload,
} from '../api/client'
import type { Cluster } from '../api/types'
import {
  type ManagedAct,
  managedByLabel,
  managedNotice,
  managedSelectionNotice,
} from '../lib/managedBy'
import type { BulkActionName, SelectedRow } from '../lib/selection'
import { followWrite } from '../lib/live'
import { BULK_ACTION_LABEL } from '../lib/selection'
import { useResult } from '../state/result-context'
import { Button, Notice, Sheet } from './primitives'

/*
 * Running one action over a selection.
 *
 * The whole surface exists because of one asymmetry: deciding to delete eight
 * finished pods takes a second and doing it one row at a time takes eight
 * confirmations, of which the last six are dismissed without reading. So the
 * decision is confirmed once, against a list of exactly what it will touch, and
 * then carried out.
 *
 * What it is *not* is a bulk API. There is no route that takes eight names:
 * each row is its own call down the same impersonated tunnel, its own line in
 * the audit trail and its own answer from the cluster — which is why this panel
 * reports per row rather than as one success or one failure. Four deleted, one
 * refused by RBAC and three still pending is the honest outcome of a mixed
 * selection, and no single response could carry it.
 *
 * A run where everything landed closes itself: the result is said in the corner
 * and the page behind re-reads quietly. It stays open only to say what was
 * refused, which is the one outcome that needs reading row by row.
 *
 * The calls are sequential. A selection is small (it is what fits on a screen
 * and was ticked by hand), and the thing on the other end is somebody's API
 * server: eight parallel writes to save two seconds is the wrong trade for a
 * gateway whose whole point is that it is the calm path to the cluster.
 */

/** What happened to one row, as it happens. */
interface RowOutcome {
  state: 'pending' | 'running' | 'done' | 'failed'
  message?: string
}

const ACTION_ICON: Record<BulkActionName, typeof Trash2> = {
  delete: Trash2,
  restart: RotateCcw,
  suspend: Pause,
  resume: Play,
  cordon: Ban,
  uncordon: CircleCheck,
  run: Zap,
}

/**
 * What the action is, said once, in the operator's terms rather than the API's.
 * Delete gets the sentence about tense that the backend's own message carries:
 * a delete is a request for removal, and a pod with a grace period is still in
 * the list when it comes back.
 */
const ACTION_BLURB: Record<BulkActionName, string> = {
  delete: 'Anything they own goes with them. A controller may replace them.',
  restart: 'Replaces every pod these workloads own, one batch at a time.',
  suspend: 'Stops the schedule firing. Runs in flight continue.',
  resume: 'The schedule fires again at its next time. Missed runs are not made up.',
  cordon: 'Stops new pods landing on this node. Running pods stay.',
  uncordon: 'New pods can land on this node again.',
  run: 'Creates a Job now from the template. Delete it yourself when done.',
}

/** The same, over one object. */
const ONE_BLURB: Record<BulkActionName, string> = {
  ...ACTION_BLURB,
  delete: 'Anything it owns goes with it. A controller may replace it.',
  restart: 'Replaces every pod it owns, one batch at a time.',
}

/** The same acts once they landed. A delete is still only a request. */
const ACTION_DONE: Record<BulkActionName, string> = {
  delete: 'Marked for deletion',
  restart: 'Restarting',
  suspend: 'Suspended',
  resume: 'Resumed',
  cordon: 'Cordoned',
  uncordon: 'Uncordoned',
  run: 'Job created',
}

/**
 * Which managed-by wording an action reads. Firing a CronJob makes a new Job
 * nothing manages, and a node is nobody's GitOps object, so neither has one.
 */
const MANAGED_ACT: Record<BulkActionName, ManagedAct | null> = {
  delete: 'delete',
  restart: 'restart',
  suspend: 'change',
  resume: 'change',
  cordon: null,
  uncordon: null,
  run: null,
}

export function BulkActionSheet({
  cluster,
  action,
  rows,
  onClose,
}: {
  cluster: Cluster
  action: BulkActionName
  rows: SelectedRow[]
  onClose: () => void
}) {
  const report = useResult()
  const [outcomes, setOutcomes] = useState<Record<string, RowOutcome>>({})
  const [busy, setBusy] = useState(false)
  const [ran, setRan] = useState(false)
  // Closing does not stop a run, so what it came to has to be said elsewhere.
  const open = useRef(true)
  useEffect(() => {
    open.current = true
    return () => {
      open.current = false
    }
  }, [])

  const Icon = ACTION_ICON[action]
  const destructive = action === 'delete'
  const label = BULK_ACTION_LABEL[action]
  const managedAct = MANAGED_ACT[action]
  const managed = managedAct ? managedSelectionNotice(rows, managedAct) : null

  // One Kind, or several. "3 Pods" is worth saying; "5 objects" is what a mixed
  // selection honestly is, and inventing a plural for it would be worse.
  const kinds = new Set(rows.map((row) => row.label))
  const only = rows.length === 1 ? rows[0] : null
  const subject = only
    ? only.label
    : kinds.size === 1
      ? `${rows.length} ${[...kinds][0]}s`
      : `${rows.length} objects`

  async function run() {
    if (busy) return
    setBusy(true)
    setRan(true)
    setOutcomes(Object.fromEntries(rows.map((row) => [row.key, { state: 'pending' as const }])))

    let refused = 0
    let message = ''
    for (const row of rows) {
      setOutcomes((current) => ({ ...current, [row.key]: { state: 'running' } }))
      try {
        const result = await runOne(cluster.id, action, row)
        message = result
        setOutcomes((current) => ({
          ...current,
          [row.key]: { state: 'done', message: result },
        }))
      } catch (err) {
        // The cluster's own words. A refusal here is almost always its RBAC
        // answering — the call is impersonated like every other — and
        // translating that into "something went wrong" would hide the one
        // sentence that says what to do about it.
        refused += 1
        setOutcomes((current) => ({
          ...current,
          [row.key]: { state: 'failed', message: errorMessage(err, 'The cluster refused this.') },
        }))
      }
    }

    setBusy(false)
    // Once, at the end: a page re-read after every row would redraw the table
    // behind this eight times.
    if (refused < rows.length) followWrite()
    if (refused === 0) {
      report({
        tone: 'ok',
        title: ACTION_DONE[action],
        // Firing a schedule made something with a name of its own.
        body: only ? (action === 'run' ? message : only.name) : subject,
      })
      if (open.current) onClose()
    } else if (!open.current) {
      report({
        tone: refused === rows.length ? 'error' : 'warn',
        title: `${label} ${subject}: ${refused} of ${rows.length} refused`,
      })
    }
  }

  const failed = rows.filter((row) => outcomes[row.key]?.state === 'failed').length
  const done = rows.filter((row) => outcomes[row.key]?.state === 'done').length

  return (
    <Sheet
      eyebrow={cluster.name}
      title={`${label} ${subject}`}
      onClose={onClose}
      footer={
        <>
          {/* A destructive question opens on its way out, as a confirmation does. */}
          <Button
            type="button"
            variant="ghost"
            onClick={onClose}
            data-autofocus={destructive ? true : undefined}
          >
            {ran ? 'Close' : 'Cancel'}
          </Button>
          {ran ? null : (
            <Button
              type="button"
              variant={destructive ? 'danger' : 'primary'}
              onClick={() => void run()}
              disabled={busy || rows.length === 0}
              data-autofocus={destructive ? undefined : true}
            >
              <Icon aria-hidden="true" className="size-4" />
              {only ? label : `${label} ${subject}`}
            </Button>
          )}
        </>
      }
    >
      {ran ? null : (
        <p className="text-body text-muted">
          {only ? ONE_BLURB[action] : ACTION_BLURB[action]}
          {only ? null : ' Each one is a separate call, and some may be refused.'}
        </p>
      )}

      {/* Before the click, like the RBAC line below: something else writing
          these objects is a reason to stop, not something to learn afterwards. */}
      {managed && !ran ? <Notice tone={managed.tone}>{managed.text}</Notice> : null}

      {ran && !busy && failed > 0 && !only ? (
        <Notice tone={done > 0 ? 'warn' : 'error'}>
          {done} of {rows.length} went through, {failed} refused.
        </Notice>
      ) : null}

      <ul className="flex flex-col divide-y divide-line-soft rounded-card border border-line-soft">
        {rows.map((row) => {
          const outcome = outcomes[row.key]
          const managedBy =
            managedAct && row.managedBy && managedNotice(row.managedBy, row.label, managedAct)
              ? row.managedBy
              : undefined
          return (
            <li key={row.key} className="flex items-start gap-2.5 px-3 py-2">
              <OutcomeGlyph state={outcome?.state} />
              <span className="min-w-0 flex-1">
                <span className="block font-data text-body break-all text-fg">{row.name}</span>
                <span className="block truncate text-meta text-faint">
                  {row.label}
                  {row.namespace ? ` · ${row.namespace}` : ''}
                </span>
                {managedBy ? (
                  <span
                    className={`block truncate text-meta ${
                      managedBy.reverts ? 'text-warn' : 'text-muted'
                    }`}
                  >
                    Managed by {managedByLabel(managedBy)}
                  </span>
                ) : null}
                {outcome?.message ? (
                  <span
                    className={`mt-0.5 block text-meta ${
                      outcome.state === 'failed' ? 'text-danger' : 'text-muted'
                    }`}
                  >
                    {outcome.message}
                  </span>
                ) : null}
              </span>
            </li>
          )
        })}
      </ul>
    </Sheet>
  )
}

/**
 * Where a row has got to. It is a glyph and not a colour alone, the same rule a
 * `Pill` follows: a running row and a refused one have to be told apart by
 * shape as well as by tone.
 */
function OutcomeGlyph({ state }: { state?: RowOutcome['state'] }) {
  switch (state) {
    case 'running':
      return <Loader2 aria-label="Running" className="mt-0.5 size-3.5 shrink-0 animate-spin text-accent" />
    case 'done':
      return <Check aria-label="Done" className="mt-0.5 size-3.5 shrink-0 text-ok" />
    case 'failed':
      return <X aria-label="Refused" className="mt-0.5 size-3.5 shrink-0 text-danger" />
    default:
      return (
        <span
          aria-hidden="true"
          className="mt-1.5 size-1.5 shrink-0 rounded-full bg-line"
        />
      )
  }
}

/**
 * One row, one call. The action names the route rather than the route taking
 * the action, so a kind that cannot answer for one never reaches here — the
 * selection decided that before the sheet opened.
 */
async function runOne(
  clusterId: number,
  action: BulkActionName,
  row: SelectedRow,
): Promise<string> {
  switch (action) {
    case 'delete': {
      const result = await deleteResourceObject(clusterId, row.kind, row.name, row.namespace)
      return result.message
    }
    case 'restart': {
      const result = await restartWorkload(clusterId, row.kind, row.name, row.namespace)
      return result.message
    }
    case 'suspend':
    case 'resume': {
      const result = await suspendWorkload(
        clusterId,
        row.kind,
        row.name,
        row.namespace,
        action === 'suspend',
      )
      return result.message
    }
    case 'cordon':
    case 'uncordon': {
      const result = await setNodeSchedulable(clusterId, row.name, action === 'cordon')
      return result.message
    }
    case 'run': {
      const result = await runCronJob(clusterId, row.name, row.namespace)
      return result.message
    }
  }
}
