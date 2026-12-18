import { useState } from 'react'
import { Scaling } from 'lucide-react'

import { errorMessage, resizePod } from '../api/client'
import type { Cluster, Pod } from '../api/types'
import { followWrite } from '../lib/live'
import {
  RESIZE_FIELDS,
  type ResizeForm,
  resizeChanges,
  resizeErrors,
  resizeForm,
  resizeRestarts,
} from '../lib/podResize'
import { useResult } from '../state/result-context'
import { Button, Field, Notice, Select, Sheet, TextInput } from './primitives'

/*
 * More CPU or memory for a running container, without restarting it.
 *
 * One container at a time, because that is what the write is and what a
 * mistake is easiest to see in. It closes once the cluster has taken the write;
 * whether the node could apply it is the pod's own state, on the drawer behind.
 */
export function PodResizeSheet({
  cluster,
  pod,
  onClose,
}: {
  cluster: Cluster
  pod: Pod
  onClose: () => void
}) {
  const report = useResult()
  // The pod behind this sheet is re-read while it is open; what is being edited
  // is what was on screen when it was opened.
  const [containers] = useState(pod.containers)
  const [name, setName] = useState(containers[0]?.name ?? '')
  const container = containers.find((entry) => entry.name === name) ?? containers[0]
  const was = resizeForm(container)
  const [now, setNow] = useState<ResizeForm>(was)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const errors = resizeErrors(was, now)
  const changes = resizeChanges(was, now)
  const ready = Object.keys(errors).length === 0 && Object.keys(changes).length > 0
  const restarts = resizeRestarts(container, changes)

  async function run() {
    if (busy || !ready) return
    setBusy(true)
    setError(null)
    try {
      const result = await resizePod(cluster.id, pod.name, pod.namespace, container.name, changes)
      followWrite()
      report({ tone: 'ok', title: 'Resizing', body: result.message })
      onClose()
    } catch (err) {
      setError(errorMessage(err, 'The cluster refused to resize this container.'))
      setBusy(false)
    }
  }

  return (
    <Sheet
      title="Resize pod"
      eyebrow={cluster.name}
      onClose={onClose}
      onSubmit={(event) => {
        event.preventDefault()
        void run()
      }}
      footer={
        <>
          <Button type="button" variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" disabled={busy || !ready}>
            <Scaling aria-hidden="true" className="size-4" />
            {busy ? 'Working…' : 'Resize'}
          </Button>
        </>
      }
    >
      <div>
        <p className="font-data text-body font-medium break-all text-fg">{pod.name}</p>
        <p className="text-meta text-faint">{pod.namespace}</p>
      </div>

      {error ? <Notice tone="error">{error}</Notice> : null}

      {containers.length > 1 ? (
        <Field label="Container" htmlFor="resize-container">
          <Select
            id="resize-container"
            value={container.name}
            onChange={(event) => {
              const next = containers.find((entry) => entry.name === event.target.value)
              if (!next) return
              setName(next.name)
              setNow(resizeForm(next))
              setError(null)
            }}
          >
            {containers.map((entry) => (
              <option key={entry.name} value={entry.name}>
                {entry.name}
              </option>
            ))}
          </Select>
        </Field>
      ) : null}

      <div className="grid gap-4 sm:grid-cols-2">
        {RESIZE_FIELDS.map(({ field, label }) => (
          <Field key={field} label={label} htmlFor={`resize-${field}`} error={errors[field]}>
            <TextInput
              id={`resize-${field}`}
              value={now[field]}
              placeholder="Not set"
              autoComplete="off"
              spellCheck={false}
              onChange={(event) => setNow({ ...now, [field]: event.target.value })}
            />
          </Field>
        ))}
      </div>

      {restarts.length > 0 ? (
        <Notice tone="warn">
          {`This container restarts when its ${restarts.join(' and ')} changes.`}
        </Notice>
      ) : null}
      {pod.owner ? (
        <Notice tone="info">{`This pod only. A new pod starts with the ${pod.owner.kind}’s values.`}</Notice>
      ) : null}
    </Sheet>
  )
}
