import { useState } from 'react'
import type { FormEvent } from 'react'
import { Plus, X } from 'lucide-react'
import {
  createApplication,
  errorMessage,
  owningApplication,
  putApplicationTargets,
  updateApplication,
} from '../../api/client'
import type { Application, ApplicationTarget, Cluster } from '../../api/types'
import { describeTarget, objectValue, targetKey } from '../../lib/applications'
import { useConfirm } from '../../state/confirm-context'
import { useResult } from '../../state/result-context'
import { Button, EmptyState, Field, IconButton, Notice, Sheet, TextInput } from '../primitives'
import { CandidateFinder, IncompleteNotice } from './CandidateFinder'
import type { Found } from './CandidateFinder'
import { LabelPicker } from './LabelPicker'

/** A target before the server has given it an id. */
type Picked = Omit<ApplicationTarget, 'id'>

/**
 * Creates or edits an application: where to look, what to include, and
 * a name. The name and what is included are saved by separate calls, so a refusal
 * of the second leaves the first in place and says so; saving again picks up from
 * there.
 */
export function ApplicationSheet({
  application,
  clusters,
  onClose,
  onChanged,
  onCreated,
}: {
  application: Application | null
  clusters: Cluster[]
  onClose: () => void
  /** Something was saved, even if not everything. */
  onChanged: () => void
  /** A new application is complete. It is called instead of `onClose`. */
  onCreated: (application: Application) => void
}) {
  const confirm = useConfirm()
  const report = useResult()
  // Null until somebody types one: the name is then the first thing ticked.
  const [typed, setTyped] = useState(application?.name ?? null)
  const [description, setDescription] = useState(application?.description ?? '')
  const [described, setDescribed] = useState(description !== '')
  const [picked, setPicked] = useState<Picked[]>(application?.targets ?? [])
  const [found, setFound] = useState<Found | null>(null)
  const [saved, setSaved] = useState(application)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const name = typed ?? (picked[0] ? describeTarget(picked[0]).name : '')
  // The ticks already show what a new application holds, unless some of it is
  // from a place that is no longer on screen, or a label, which is no tick.
  const listed =
    application !== null ||
    picked.some(
      (target) =>
        target.kind === 'label' ||
        target.cluster_id !== found?.cluster.id ||
        target.namespace !== found.namespace,
    )
  const keys = new Set(picked.map(targetKey))
  const before = application?.targets ?? []
  const removed = before.filter((target) => !keys.has(targetKey(target)))
  const targetsChanged = removed.length > 0 || picked.length !== before.length

  function toggle(target: Picked) {
    const key = targetKey(target)
    setPicked((current) =>
      current.some((entry) => targetKey(entry) === key)
        ? current.filter((entry) => targetKey(entry) !== key)
        : [...current, target],
    )
  }

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy) return
    if (!application && picked.length === 0) {
      setError(found ? 'Tick a release or an object, or add a label.' : 'Choose a namespace first.')
      return
    }
    if (!name.trim()) {
      setError('Enter a name.')
      document.getElementById('application-name')?.focus()
      return
    }
    if (removed.length > 0) {
      // The server deletes the access on a cluster with the last thing there.
      const emptied = removed
        .filter((target) => !picked.some((entry) => entry.cluster_id === target.cluster_id))
        .map((target) => target.cluster_name)
      const lost =
        emptied.length > 0
          ? ` Adding it back does not restore their access on ${[...new Set(emptied)].join(', ')}.`
          : ''
      const agreed = await confirm({
        eyebrow: [...new Set(removed.map((target) => target.cluster_name))].join(', '),
        title: `Remove ${removed.map((target) => describeTarget(target).name).join(', ')} from ${application?.name}?`,
        body: `People with access to ${application?.name} stop reaching it at their next call. Nothing is changed in the cluster.${lost}`,
        confirmLabel: 'Remove',
        tone: 'danger',
      })
      if (!agreed) return
    }

    setBusy(true)
    setError(null)
    let current = saved
    try {
      if (!current) {
        current = await createApplication(name.trim(), description.trim())
      } else if (name.trim() !== current.name || description.trim() !== current.description) {
        await updateApplication(current.id, name.trim(), description.trim())
        current = { ...current, name: name.trim(), description: description.trim() }
      }
    } catch (err) {
      setError(errorMessage(err, 'Could not save the application.'))
      setBusy(false)
      return
    }
    setSaved(current)

    if (targetsChanged) {
      try {
        await putApplicationTargets(
          current.id,
          picked.map(({ cluster_id, namespace, kind, value }) => ({
            cluster_id,
            namespace,
            kind,
            value,
          })),
        )
      } catch (err) {
        const owner = owningApplication(err)
        const reason = errorMessage(err, 'The server did not say why.')
        setError(
          `What you ticked was not saved. ${reason}${owner && !reason.includes(owner.name) ? ` It belongs to ${owner.name}.` : ''}`,
        )
        setBusy(false)
        onChanged()
        return
      }
    }
    onChanged()
    report({
      tone: 'ok',
      title: `${application ? 'Saved' : 'Created'} ${current.name}`,
      link: { to: '/admin/audit', label: 'See it in the audit trail' },
    })
    if (application) onClose()
    else onCreated({ ...current, targets: picked.map((target, index) => ({ ...target, id: index })) })
  }

  return (
    <Sheet
      width="lg"
      title={application ? `Edit ${application.name}` : 'Create application'}
      onClose={onClose}
      onSubmit={save}
      footer={
        <>
          <Button type="button" variant="ghost" onClick={onClose}>
            Cancel
          </Button>
          <Button type="submit" variant="primary" disabled={busy}>
            {busy ? 'Saving…' : saved ? 'Save' : 'Create application'}
          </Button>
        </>
      }
    >
      <CandidateFinder clusters={clusters} onFound={setFound} />
      {found ? <Choices found={found} keys={keys} application={application} onToggle={toggle} /> : null}

      {listed ? (
        <section aria-label="In this application" className="flex flex-col gap-3">
          <h3 className="text-heading text-fg">In this application</h3>
          {picked.length === 0 ? (
            <p className="text-body text-muted">Nothing yet.</p>
          ) : (
            <ul className="rounded-card border border-line-soft">
              {picked.map((target) => {
                const { name: called, type } = describeTarget(target)
                return (
                  <li
                    key={targetKey(target)}
                    className="flex items-center gap-3 border-b border-line-soft px-4 py-2 last:border-0"
                  >
                    <span className="min-w-0 flex-1">
                      <span className="block font-data text-body text-fg [overflow-wrap:anywhere]">
                        {called}
                      </span>
                      <span className="block text-meta text-muted">
                        {type} · {target.cluster_name} · {target.namespace}
                      </span>
                    </span>
                    <IconButton
                      type="button"
                      label={`Remove ${type} ${called} on ${target.cluster_name}`}
                      onClick={() => toggle(target)}
                    >
                      <X aria-hidden="true" className="size-3.5" />
                    </IconButton>
                  </li>
                )
              })}
            </ul>
          )}
        </section>
      ) : null}

      <Field label="Name" htmlFor="application-name">
        <TextInput
          id="application-name"
          autoComplete="off"
          value={name}
          onChange={(event) => setTyped(event.target.value)}
        />
      </Field>
      {described ? (
        <Field label="Description" htmlFor="application-description" hint="Optional.">
          <TextInput
            id="application-description"
            autoFocus={!application?.description}
            value={description}
            onChange={(event) => setDescription(event.target.value)}
          />
        </Field>
      ) : (
        <Button
          type="button"
          variant="ghost"
          size="sm"
          className="self-start"
          onClick={() => setDescribed(true)}
        >
          <Plus aria-hidden="true" className="size-3.5" />
          Add a description
        </Button>
      )}

      {error ? <Notice tone="error">{error}</Notice> : null}
    </Sheet>
  )
}

/** One thing to tick. What is taken names who has it. */
interface Choice {
  target: Picked
  taken: string | null
}

/** What one look found, to tick: the Helm releases first, then everything else. */
function Choices({
  found,
  keys,
  application,
  onToggle,
}: {
  found: Found
  keys: Set<string>
  application: Application | null
  onToggle: (target: Picked) => void
}) {
  const { cluster, namespace, candidates } = found
  const at = { cluster_id: cluster.id, cluster_name: cluster.name, environment: cluster.environment }

  const releases = candidates.releases.map<Choice>((release) => ({
    target: { ...at, namespace: release.namespace, kind: 'helm_release', value: release.name },
    taken:
      release.application && release.application.id !== application?.id
        ? release.application.name
        : null,
  }))
  const objects = candidates.objects.map<Choice>((object) => ({
    target: { ...at, namespace: object.namespace, kind: 'object', value: objectValue(object) },
    taken: null,
  }))
  // The server lists only objects nobody owns. This application's own belong here
  // too, so one taken out by mistake can be ticked again.
  const listed = new Set(objects.map((choice) => targetKey(choice.target)))
  for (const target of application?.targets ?? []) {
    if (target.kind !== 'object' || target.cluster_id !== cluster.id) continue
    if (target.namespace !== namespace || listed.has(targetKey(target))) continue
    objects.push({ target, taken: null })
  }

  const where = `${namespace} on ${cluster.name}`
  return (
    <>
      <IncompleteNotice candidates={candidates} />
      {releases.length + objects.length === 0 && !candidates.incomplete ? (
        <EmptyState title={`Nothing to add in ${where}`} />
      ) : null}
      <ChoiceList title={`Helm releases in ${where}`} choices={releases} keys={keys} onToggle={onToggle} />
      <ChoiceList title={`Other objects in ${where}`} choices={objects} keys={keys} onToggle={onToggle} />
      <LabelPicker
        key={where}
        cluster={cluster}
        namespace={namespace}
        applicationId={application?.id ?? null}
        added={(value) => keys.has(targetKey({ ...at, namespace, kind: 'label', value }))}
        onAdd={(value) => onToggle({ ...at, namespace, kind: 'label', value })}
      />
    </>
  )
}

function ChoiceList({
  title,
  choices,
  keys,
  onToggle,
}: {
  title: string
  choices: Choice[]
  keys: Set<string>
  onToggle: (target: Picked) => void
}) {
  if (choices.length === 0) return null
  return (
    <fieldset className="min-w-0 rounded-card border border-line-soft px-4 pb-2">
      <legend className="label px-1">{title}</legend>
      {choices.map(({ target, taken }) => {
        const { name, type } = describeTarget(target)
        const aside = taken ? `Belongs to ${taken}` : target.kind === 'object' ? type : null
        return (
          <label
            key={targetKey(target)}
            className={`flex min-h-9 items-center gap-2.5 py-1 text-body ${taken ? 'text-muted' : 'cursor-pointer text-fg'}`}
          >
            <input
              type="checkbox"
              className="size-4 shrink-0 accent-[var(--color-accent)]"
              checked={keys.has(targetKey(target))}
              disabled={taken !== null}
              onChange={() => onToggle(target)}
            />
            <span className="flex min-w-0 flex-wrap items-baseline gap-x-2.5">
              <span className="min-w-0 font-data [overflow-wrap:anywhere]">{name}</span>
              {aside ? ' ' : null}
              {aside ? <span className="text-meta text-muted">{aside}</span> : null}
            </span>
          </label>
        )
      })}
    </fieldset>
  )
}
