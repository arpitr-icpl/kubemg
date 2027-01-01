import { useEffect, useId, useState } from 'react'
import { Search } from 'lucide-react'
import { errorMessage, fetchApplicationCandidates, fetchNamespaces } from '../../api/client'
import type { ApplicationCandidates, Cluster } from '../../api/types'
import { hasTunnel } from '../../lib/navigation'
import { Button, Field, Notice, Select, TextInput } from '../primitives'

/** What one look found, with where it looked, which the controls may have left since. */
export interface Found {
  cluster: Cluster
  namespace: string
  candidates: ApplicationCandidates
}

/** One look to make. A new object is a new look, even at the same place. */
interface Look {
  cluster: Cluster
  namespace: string
  /** How long to wait first, so arrowing through the list reads only where it stops. */
  after: number
}

const SETTLE_MS = 250

/**
 * Picks a cluster and a namespace, and reads what an application could be made
 * of as soon as a namespace is chosen. `onFound` must keep its identity: a new
 * one looks again.
 */
export function CandidateFinder({
  clusters,
  onFound,
}: {
  clusters: Cluster[]
  onFound: (found: Found | null) => void
}) {
  const id = useId()
  // An application is read through an agent, so a direct cluster cannot hold one.
  const usable = clusters.filter((cluster) => cluster.connection_mode === 'agent')
  const [picked, setPicked] = useState<number | null>(null)
  const cluster =
    usable.find((entry) => entry.id === picked) ?? usable.find(hasTunnel) ?? usable[0]
  const [namespace, setNamespace] = useState('')
  const [namespaces, setNamespaces] = useState<string[] | null>(null)
  /** Why there is no list to choose from, so the name is typed. */
  const [unlisted, setUnlisted] = useState<string | null>(null)
  const [look, setLook] = useState<Look | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const clusterId = cluster?.id
  const connected = cluster !== undefined && hasTunnel(cluster)
  useEffect(() => {
    setNamespaces(null)
    setUnlisted(null)
    if (clusterId === undefined || !connected) return
    let live = true
    fetchNamespaces(clusterId)
      .then((answer) => {
        if (!live) return
        setNamespaces(answer.namespaces.map((entry) => entry.name).sort())
        if (answer.namespaces.length === 0) setUnlisted('No namespaces were listed.')
      })
      .catch((err) => {
        if (live) setUnlisted(errorMessage(err, 'The list could not be read.'))
      })
    return () => {
      live = false
    }
  }, [clusterId, connected])

  useEffect(() => {
    onFound(null)
    setError(null)
    setBusy(look !== null)
    if (!look) return
    let live = true
    const { cluster: at, namespace: wanted, after } = look
    const timer = setTimeout(() => {
      fetchApplicationCandidates(at.id, wanted)
        .then((candidates) => {
          if (live) onFound({ cluster: at, namespace: wanted, candidates })
        })
        .catch((err) => {
          if (live) setError(errorMessage(err, `Could not read ${wanted} on ${at.name}.`))
        })
        .finally(() => {
          if (live) setBusy(false)
        })
    }, after)
    return () => {
      live = false
      clearTimeout(timer)
    }
  }, [look, onFound])

  if (!cluster) {
    return <Notice tone="warn">Applications need a cluster connected through the agent.</Notice>
  }

  const lookNow = () => {
    const wanted = namespace.trim()
    if (!wanted) {
      setError('Enter a namespace.')
      document.getElementById(`${id}-namespace`)?.focus()
      return
    }
    setLook({ cluster, namespace: wanted, after: 0 })
  }

  const typing = unlisted !== null
  return (
    <div className="flex flex-col gap-3">
      <div className="grid items-start gap-3 sm:grid-cols-2">
        <Field label="Cluster" htmlFor={`${id}-cluster`}>
          <Select
            id={`${id}-cluster`}
            value={cluster.id}
            onChange={(event) => {
              setPicked(Number(event.target.value))
              setNamespace('')
              setLook(null)
            }}
          >
            {usable.map((entry) => (
              <option key={entry.id} value={entry.id} disabled={!hasTunnel(entry)}>
                {hasTunnel(entry) ? entry.name : `${entry.name} (not connected)`}
              </option>
            ))}
          </Select>
        </Field>
        <Field
          label="Namespace"
          htmlFor={`${id}-namespace`}
          hint={typing ? `${unlisted} Type the name.` : undefined}
        >
          {typing ? (
            <TextInput
              id={`${id}-namespace`}
              autoComplete="off"
              spellCheck={false}
              value={namespace}
              onChange={(event) => setNamespace(event.target.value)}
              onKeyDown={(event) => {
                // Enter looks here; it must not save the form this may sit in.
                if (event.key !== 'Enter') return
                event.preventDefault()
                lookNow()
              }}
            />
          ) : (
            <Select
              id={`${id}-namespace`}
              value={namespace}
              onChange={(event) => {
                const wanted = event.target.value
                setNamespace(wanted)
                setLook(wanted ? { cluster, namespace: wanted, after: SETTLE_MS } : null)
              }}
            >
              <option value="">{connected && !namespaces ? 'Loading…' : 'Choose…'}</option>
              {(namespaces ?? []).map((entry) => (
                <option key={entry} value={entry}>
                  {entry}
                </option>
              ))}
            </Select>
          )}
        </Field>
      </div>
      {!connected ? <Notice tone="warn">{cluster.name} is not connected.</Notice> : null}
      {error ? <Notice tone="error">{error}</Notice> : null}
      {connected && (typing || look) ? (
        <Button type="button" size="sm" onClick={lookNow} disabled={busy} className="self-start">
          <Search aria-hidden="true" className="size-3.5" />
          {busy ? 'Searching…' : look ? 'Search again' : 'Search'}
        </Button>
      ) : null}
    </div>
  )
}

/** Said above a list that is short, with the server's reason. */
export function IncompleteNotice({ candidates }: { candidates: ApplicationCandidates }) {
  if (!candidates.incomplete) return null
  return (
    <Notice tone="warn">
      This list is not complete.{candidates.reason ? ` ${candidates.reason}` : ''}
    </Notice>
  )
}
