import { useEffect, useState } from 'react'
import { RotateCcw, SlidersHorizontal } from 'lucide-react'
import {
  errorMessage,
  fetchWorkloadAutoscaler,
  restartWorkload,
  scaleWorkload,
} from '../api/client'
import type { Cluster, ManagedBy } from '../api/types'
import { followWrite } from '../lib/live'
import type { ResourceKey } from '../lib/resources'
import { useResult } from '../state/result-context'
import { ManagedByNotice } from './ManagedByNotice'
import { Button, Field, Notice, Sheet, TextInput } from './primitives'

/*
 * Scale and rollout restart, as the two small questions they deserve to be.
 *
 * Both are already possible on the YAML tab, and that is the point: changing one
 * integer by hand-editing a thousand-line manifest is a poor way to do the most
 * common thing anyone does to a workload, and asking for a rollout by typing a
 * timestamp into an annotation is not something anyone should have to remember.
 *
 * It is the same dialog from a row and from the object's drawer, and it closes
 * once the cluster has taken the write: what comes of it is on the page behind,
 * which re-reads itself (`followWrite`).
 *
 * Neither action is a privilege the console did not already have. The write goes
 * down the same impersonated tunnel as every other call, so a `view` grant is
 * refused by the cluster's own RBAC and every action is in the audit trail —
 * which is why a failure here is shown in the cluster's own words rather than
 * translated.
 */

export type WorkloadActionName = 'scale' | 'restart'

/** WorkloadActionTarget is one workload, and what is about to be asked of it. */
export interface WorkloadActionTarget {
  action: WorkloadActionName
  kind: ResourceKey
  /** The singular Kind, for the dialog's own words: "Scale Deployment". */
  label: string
  name: string
  namespace?: string
  /** The replica count the list or the describe already read, for the prefill. */
  replicas?: number
  /** What else reconciles this workload, off the describe already on screen. */
  managedBy?: ManagedBy
}

/** The ceiling the backend enforces; repeated here so the field says so first. */
const MAX_REPLICAS = 1000

/**
 * The kinds an HorizontalPodAutoscaler can own. Asking about any other kind is
 * a mistake the backend names rather than an empty answer, so this panel only
 * asks where the question makes sense — a DaemonSet has no `scale` subresource
 * for an autoscaler to write.
 */
const AUTOSCALABLE: readonly ResourceKey[] = ['deployments', 'statefulsets', 'replicasets']

export function WorkloadActionDialog({
  cluster,
  target,
  onClose,
}: {
  cluster: Cluster
  target: WorkloadActionTarget
  onClose: () => void
}) {
  const report = useResult()
  const scaling = target.action === 'scale'

  // Null until somebody types: the count may still be on its way, and a number
  // made up meanwhile would be one Enter away from being what is asked for.
  const [typed, setReplicas] = useState<string | null>(null)
  const replicas = typed ?? (target.replicas === undefined ? '' : String(target.replicas))
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  /*
   * Whether an autoscaler owns this number.
   *
   * Without it this control lies by omission: the write succeeds, reports the
   * count it set, and is reverted on the autoscaler's next pass with nothing
   * anywhere saying why. It is read when the panel opens rather than reported
   * after the write, because being told before is the difference between a
   * decision and a surprise — and it is deliberately not a *refusal*: forcing a
   * floor by hand while debugging is legitimate, and the manifest editor could
   * always do it anyway.
   *
   * A read that fails leaves the notice absent. It is context, not a
   * precondition, and failing to open the scale control because an optional
   * question could not be answered would be the worse trade.
   */
  const [autoscaler, setAutoscaler] = useState<string | null>(null)

  useEffect(() => {
    if (!scaling || !AUTOSCALABLE.includes(target.kind)) return
    let live = true
    void fetchWorkloadAutoscaler(cluster.id, target.kind, target.name, target.namespace)
      .then((answer) => {
        if (live) setAutoscaler(answer.notice ?? null)
      })
      .catch(() => {})
    return () => {
      live = false
    }
  }, [cluster.id, scaling, target.kind, target.name, target.namespace])

  const count = Number(replicas)
  const valid =
    replicas.trim() !== '' && Number.isInteger(count) && count >= 0 && count <= MAX_REPLICAS

  async function run() {
    if (busy) return
    setBusy(true)
    setError(null)
    try {
      const result = scaling
        ? await scaleWorkload(cluster.id, target.kind, target.name, target.namespace, count)
        : await restartWorkload(cluster.id, target.kind, target.name, target.namespace)
      followWrite()
      report({ tone: 'ok', title: scaling ? 'Scaled' : 'Restarting', body: result.message })
      onClose()
    } catch (err) {
      setError(
        errorMessage(
          err,
          scaling
            ? 'The cluster refused to scale this workload.'
            : 'The cluster refused to restart this workload.',
        ),
      )
      setBusy(false)
    }
  }

  return (
    <Sheet
      title={`${scaling ? 'Scale' : 'Restart'} ${target.label}`}
      eyebrow={cluster.name}
      onClose={onClose}
      onSubmit={(event) => {
        event.preventDefault()
        if (valid || !scaling) void run()
      }}
      footer={
        <>
          <Button type="button" variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button
            type="submit"
            variant="primary"
            disabled={busy || (scaling && !valid)}
            data-autofocus={scaling ? undefined : true}
          >
            {scaling ? (
              <SlidersHorizontal aria-hidden="true" className="size-4" />
            ) : (
              <RotateCcw aria-hidden="true" className="size-4" />
            )}
            {busy ? 'Working…' : scaling ? 'Scale' : 'Restart'}
          </Button>
        </>
      }
    >
      <div>
        <p className="font-data text-body font-medium break-all text-fg">{target.name}</p>
        {target.namespace ? <p className="text-meta text-faint">{target.namespace}</p> : null}
      </div>

      {error ? <Notice tone="error">{error}</Notice> : null}

      {scaling ? (
        <>
          <Field
            label="Replicas"
            htmlFor="workload-replicas"
            hint={
              target.replicas === undefined
                ? `Between 0 and ${MAX_REPLICAS}.`
                : `Currently ${target.replicas}. Between 0 and ${MAX_REPLICAS}.`
            }
            error={valid || typed === null ? undefined : `Enter a whole number between 0 and ${MAX_REPLICAS}.`}
          >
            <TextInput
              id="workload-replicas"
              type="number"
              min={0}
              max={MAX_REPLICAS}
              step={1}
              autoFocus
              onFocus={(event) => event.target.select()}
              value={replicas}
              onChange={(event) => setReplicas(event.target.value)}
            />
          </Field>
          {autoscaler ? <Notice tone="warn">{autoscaler}</Notice> : null}
          <ManagedByNotice managed={target.managedBy} label={target.label} act="change" />
          {count === 0 && valid ? (
            <Notice tone="warn">
              Scaling to zero removes every pod until you scale back up.
            </Notice>
          ) : null}
        </>
      ) : (
        <>
          <p className="text-body text-muted">
            Replaces its pods one batch at a time. One replica means brief downtime.
          </p>
          <ManagedByNotice managed={target.managedBy} label={target.label} act="restart" />
        </>
      )}
    </Sheet>
  )
}
