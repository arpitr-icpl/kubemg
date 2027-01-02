import { useId, useState } from 'react'
import { Plus, Search } from 'lucide-react'
import { errorMessage, fetchApplicationCandidates } from '../../api/client'
import type { ApplicationCandidates, Cluster } from '../../api/types'
import { describeTarget, objectValue } from '../../lib/applications'
import { Button, Field, Notice, TextInput } from '../primitives'
import { IncompleteNotice } from './CandidateFinder'

/**
 * Adds everything in a namespace that carries one label. What it matches now is
 * shown before it can be added: a label is a rule about objects that do not exist
 * yet, and the list is the only thing about it that can be checked.
 */
export function LabelPicker({
  cluster,
  namespace,
  applicationId,
  added,
  onAdd,
}: {
  cluster: Cluster
  namespace: string
  applicationId: number | null
  /** Whether a label is in the application already. */
  added: (value: string) => boolean
  onAdd: (value: string) => void
}) {
  const id = useId()
  const [typed, setTyped] = useState('')
  const [checked, setChecked] = useState<{ value: string; answer: ApplicationCandidates } | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const value = typed.trim()

  async function check() {
    if (busy) return
    if (!value) {
      setError('Enter a label.')
      return
    }
    setBusy(true)
    setError(null)
    setChecked(null)
    try {
      const answer = await fetchApplicationCandidates(cluster.id, namespace, { label: value, applicationId })
      setChecked({ value, answer })
    } catch (err) {
      setError(errorMessage(err, 'The label could not be checked.'))
    } finally {
      setBusy(false)
    }
  }

  // An answer about another label says nothing about the one typed now.
  const shown = checked?.value === value ? checked : null
  const where = `By label in ${namespace} on ${cluster.name}`
  const matches = shown?.answer.matches ?? []
  return (
    <section
      aria-label={where}
      className="flex min-w-0 flex-col gap-3 rounded-card border border-line-soft p-4"
    >
      <span className="label">{where}</span>
      <div className="flex items-end gap-2">
        <div className="min-w-0 flex-1">
          <Field label="Label" htmlFor={id}>
            <TextInput
              id={id}
              autoComplete="off"
              spellCheck={false}
              placeholder="app.kubernetes.io/part-of=shop"
              value={typed}
              onChange={(event) => setTyped(event.target.value)}
              onKeyDown={(event) => {
                // Enter checks the label; it must not save the form this sits in.
                if (event.key !== 'Enter') return
                event.preventDefault()
                void check()
              }}
            />
          </Field>
        </div>
        <Button type="button" onClick={() => void check()} disabled={busy}>
          <Search aria-hidden="true" className="size-3.5" />
          {busy ? 'Checking…' : 'Check'}
        </Button>
      </div>
      {error ? <Notice tone="error">{error}</Notice> : null}
      {shown ? (
        <>
          <IncompleteNotice candidates={shown.answer} />
          {matches.length === 0 ? (
            <span className="text-body text-muted">Nothing has this label now.</span>
          ) : (
            <ul aria-label={`Objects with ${shown.value}`} className="flex flex-col gap-1">
              {matches.map((match) => {
                const { name, type } = describeTarget({ kind: 'object', value: objectValue(match) })
                return (
                  <li key={objectValue(match)} className="text-body text-fg">
                    <span className="font-data [overflow-wrap:anywhere]">{name}</span>{' '}
                    <span className="text-meta text-muted">
                      {match.application ? `Not included: also in ${match.application.name}` : type}
                    </span>
                  </li>
                )
              })}
            </ul>
          )}
          <Notice tone="warn">
            Anyone who can edit labels in {namespace} can change who sees what.
          </Notice>
          <Button
            type="button"
            size="sm"
            className="self-start"
            disabled={added(shown.value)}
            onClick={() => onAdd(shown.value)}
          >
            <Plus aria-hidden="true" className="size-3.5" />
            {added(shown.value) ? 'Added' : 'Add this label'}
          </Button>
        </>
      ) : null}
    </section>
  )
}
