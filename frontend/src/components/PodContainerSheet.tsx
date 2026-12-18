import { useState } from 'react'
import { Plus } from 'lucide-react'

import { addPodContainer, errorMessage } from '../api/client'
import type { Cluster, Pod } from '../api/types'
import { followWrite } from '../lib/live'
import { EMPTY_RESOURCES, resizeChanges, resizeErrors } from '../lib/podResize'
import { useResult } from '../state/result-context'
import { ContainerResourceFields } from './ContainerResourceFields'
import { Button, Field, Notice, Sheet, TextArea, TextInput } from './primitives'

const NAME = /^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$/

/*
 * One more container in a running pod, without restarting it.
 *
 * What it is for is the tool somebody needs beside a process for an hour. It
 * mounts nothing and asks for no privilege, and unlike a debug container it can
 * be taken away again, from the list it is added to.
 */
export function PodContainerSheet({
  cluster,
  pod,
  onClose,
}: {
  cluster: Cluster
  pod: Pod
  onClose: () => void
}) {
  const report = useResult()
  const [name, setName] = useState('')
  const [image, setImage] = useState('')
  const [command, setCommand] = useState('')
  const [resources, setResources] = useState(EMPTY_RESOURCES)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const taken = pod.containers.some((entry) => entry.name === name)
  const nameError = taken
    ? 'This pod already has a container with that name.'
    : name !== '' && !NAME.test(name)
      ? 'Lowercase letters, digits and dashes.'
      : undefined
  const errors = resizeErrors(EMPTY_RESOURCES, resources)
  const ready =
    name !== '' && !nameError && image.trim() !== '' && Object.keys(errors).length === 0

  async function run() {
    if (busy || !ready) return
    setBusy(true)
    setError(null)
    const args = command.split('\n').filter((line) => line.trim() !== '')
    try {
      const result = await addPodContainer(cluster.id, pod.name, pod.namespace, {
        container: name,
        image: image.trim(),
        ...(args.length > 0 ? { command: args } : {}),
        ...resizeChanges(EMPTY_RESOURCES, resources),
      })
      followWrite()
      report({ tone: 'ok', title: 'Container added', body: result.message })
      onClose()
    } catch (err) {
      setError(errorMessage(err, 'The cluster refused to add this container.'))
      setBusy(false)
    }
  }

  return (
    <Sheet
      title="Add container"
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
            <Plus aria-hidden="true" className="size-4" />
            {busy ? 'Working…' : 'Add container'}
          </Button>
        </>
      }
    >
      <div>
        <p className="font-data text-body font-medium break-all text-fg">{pod.name}</p>
        <p className="text-meta text-faint">{pod.namespace}</p>
      </div>

      {error ? <Notice tone="error">{error}</Notice> : null}

      <div className="grid gap-4 sm:grid-cols-2">
        <Field label="Name" htmlFor="container-name" error={nameError}>
          <TextInput
            id="container-name"
            value={name}
            autoFocus
            autoComplete="off"
            spellCheck={false}
            onChange={(event) => setName(event.target.value)}
          />
        </Field>
        <Field label="Image" htmlFor="container-image">
          <TextInput
            id="container-image"
            value={image}
            placeholder="busybox:1.36"
            autoComplete="off"
            spellCheck={false}
            onChange={(event) => setImage(event.target.value)}
          />
        </Field>
      </div>
      <Field label="Command" htmlFor="container-command" hint="One argument per line.">
        <TextArea
          id="container-command"
          rows={3}
          value={command}
          placeholder={'sleep\n3600'}
          spellCheck={false}
          onChange={(event) => setCommand(event.target.value)}
        />
      </Field>
      <ContainerResourceFields value={resources} errors={errors} onChange={setResources} />

      <Notice tone="warn">
        An alpha feature of Kubernetes 1.38. The container is lost when the pod is replaced.
      </Notice>
    </Sheet>
  )
}
