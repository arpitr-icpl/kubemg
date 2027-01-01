import { useCallback, useEffect, useState } from 'react'
import type { FormEvent } from 'react'
import { Trash2, UsersRound } from 'lucide-react'
import {
  errorMessage,
  fetchApplicationAccess,
  fetchGroups,
  fetchUsers,
  grantApplicationAccess,
  removeApplicationAccess,
} from '../../api/client'
import type {
  Application,
  ApplicationAccess,
  ApplicationLevel,
  Group,
  SubjectType,
  User,
} from '../../api/types'
import { LEVEL_LABEL, accessHolder, applicationClusters, startingLevel } from '../../lib/applications'
import { formatInstant, relativeAge } from '../../lib/time'
import { useConfirm } from '../../state/confirm-context'
import { useResult } from '../../state/result-context'
import {
  Avatar,
  Button,
  EmptyState,
  EnvironmentTag,
  Field,
  IconButton,
  Notice,
  Pill,
  Segmented,
  Select,
  Sheet,
  TextInput,
} from '../primitives'

const AUDIT = { to: '/admin/audit', label: 'See it in the audit trail' }

/** Who reaches an application, on which cluster, how far and until when. */
export function ApplicationAccessSheet({
  application,
  created = false,
  onClose,
  onChanged,
}: {
  application: Application
  /** Opened by creating the application, so it can be skipped. */
  created?: boolean
  onClose: () => void
  onChanged: () => void
}) {
  const confirm = useConfirm()
  const report = useResult()
  const [grants, setGrants] = useState<ApplicationAccess[] | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState<number | null>(null)

  const load = useCallback(async () => {
    try {
      setGrants(await fetchApplicationAccess(application.id))
      setError(null)
    } catch (err) {
      setGrants(null)
      setError(errorMessage(err, 'Could not load who has access.'))
    }
  }, [application.id])
  useEffect(() => {
    void load()
  }, [load])

  async function changed() {
    onChanged()
    await load()
  }

  async function remove(grant: ApplicationAccess) {
    const { name } = accessHolder(grant)
    const agreed = await confirm({
      eyebrow: grant.cluster_name,
      title: `Remove ${name} from ${application.name}?`,
      body: `${name} loses ${LEVEL_LABEL[grant.level]} on ${grant.cluster_name} at the next call. An open log ends within 30 seconds.`,
      confirmLabel: 'Remove',
      tone: 'danger',
    })
    if (!agreed) return
    setBusy(grant.id)
    try {
      await removeApplicationAccess(application.id, grant.id)
      report({ tone: 'ok', title: `Removed ${name} from ${application.name}`, link: AUDIT })
      await changed()
      // The button that was pressed went with its row.
      document.getElementById('access-subject')?.focus()
    } catch (err) {
      setError(errorMessage(err, `Could not remove ${name}.`))
    } finally {
      setBusy(null)
    }
  }

  return (
    <Sheet
      width="lg"
      title={created ? `Who can see ${application.name}?` : `Access to ${application.name}`}
      onClose={onClose}
      footer={
        <Button type="button" variant="ghost" onClick={onClose}>
          {!created ? 'Close' : grants?.length ? 'Done' : 'Skip for now'}
        </Button>
      }
    >
      {error ? <Notice tone="error">{error}</Notice> : null}

      {grants === null ? (
        error ? null : (
          <p className="text-body text-muted">Loading…</p>
        )
      ) : grants.length === 0 ? (
        created ? null : <EmptyState title="Nobody has access yet" />
      ) : (
        <ul aria-label="People and groups" className="rounded-card border border-line-soft">
          {grants.map((grant) => (
            <GrantRow
              key={grant.id}
              grant={grant}
              busy={busy === grant.id}
              onRemove={() => void remove(grant)}
            />
          ))}
        </ul>
      )}

      <GrantForm application={application} grants={grants ?? []} onGranted={changed} />
    </Sheet>
  )
}

function GrantRow({
  grant,
  busy,
  onRemove,
}: {
  grant: ApplicationAccess
  busy: boolean
  onRemove: () => void
}) {
  const holder = accessHolder(grant)
  const ended = grant.expires_at !== null && new Date(grant.expires_at).getTime() <= Date.now()
  return (
    <li className="flex items-center gap-3 border-b border-line-soft px-4 py-2.5 last:border-0">
      {holder.group ? (
        <span
          aria-hidden="true"
          className="grid size-8 shrink-0 place-items-center rounded-full border border-line-soft bg-raised text-muted"
        >
          <UsersRound className="size-4" />
        </span>
      ) : (
        <Avatar name={holder.name} />
      )}
      <span className="min-w-0 flex-1">
        <span className="block font-data text-body font-medium text-fg [overflow-wrap:anywhere]">
          {holder.name}
        </span>
        <span className="block text-meta text-muted">
          {holder.group ? 'Group' : 'Person'} · {grant.cluster_name}
          {grant.expires_at ? (
            <span title={formatInstant(grant.expires_at)}>
              {' · '}
              {ended ? 'Ended' : 'Ends'} {relativeAge(grant.expires_at)}
            </span>
          ) : null}
        </span>
      </span>
      <Pill tone="idle" dot={false}>
        {LEVEL_LABEL[grant.level]}
      </Pill>
      <IconButton
        type="button"
        tone="danger"
        label={`Remove ${holder.name} on ${grant.cluster_name}`}
        disabled={busy}
        onClick={onRemove}
      >
        <Trash2 aria-hidden="true" className="size-3.5" />
      </IconButton>
    </li>
  )
}

/** When access ends. The days count from the moment it is given. */
type End = 'never' | '1' | '7' | '30' | 'date'

const ENDS: ReadonlyArray<{ value: End; label: string }> = [
  { value: 'never', label: 'No end' },
  { value: '1', label: '1 day' },
  { value: '7', label: '7 days' },
  { value: '30', label: '30 days' },
  { value: 'date', label: 'Pick a date' },
]

const DAY_MS = 86_400_000

/** Null is no end; undefined is a date that is missing or already past. */
function endOf(end: End, date: string): Date | null | undefined {
  if (end === 'never') return null
  if (end !== 'date') return new Date(Date.now() + Number(end) * DAY_MS)
  const picked = new Date(date)
  return picked.getTime() > Date.now() ? picked : undefined
}

function GrantForm({
  application,
  grants,
  onGranted,
}: {
  application: Application
  grants: ApplicationAccess[]
  onGranted: () => Promise<void>
}) {
  const report = useResult()
  const clusters = applicationClusters(application)
  const [clusterId, setClusterId] = useState(clusters[0]?.id)
  const cluster = clusters.find((entry) => entry.id === clusterId) ?? clusters[0]
  const [kind, setKind] = useState<SubjectType>('user')
  const [subject, setSubject] = useState('')
  const [level, setLevel] = useState<ApplicationLevel>(startingLevel(cluster?.environment))
  const [end, setEnd] = useState<End>('never')
  const [date, setDate] = useState('')
  const [people, setPeople] = useState<{ users: User[]; groups: Group[] } | null>(null)
  const [peopleError, setPeopleError] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [busy, setBusy] = useState(false)

  useEffect(() => {
    let live = true
    Promise.all([fetchUsers(), fetchGroups()])
      .then(([users, groups]) => {
        if (live) setPeople({ users, groups })
      })
      .catch((err) => {
        if (live) setPeopleError(errorMessage(err, 'Could not load people and groups.'))
      })
    return () => {
      live = false
    }
  }, [])

  if (!cluster) {
    return <Notice tone="info">Add a release or an object first. Access is given where it runs.</Notice>
  }

  const options =
    kind === 'user'
      ? (people?.users ?? []).map((user) => ({
          id: user.id,
          name: user.username,
          label: user.is_active ? user.username : `${user.username} (disabled)`,
        }))
      : (people?.groups ?? []).map((group) => ({ id: group.id, name: group.name, label: group.name }))
  const chosen = options.find((option) => String(option.id) === subject)
  const held = grants.find(
    (grant) =>
      grant.cluster_id === cluster.id &&
      chosen !== undefined &&
      (kind === 'user' ? grant.user?.id : grant.group?.id) === chosen.id,
  )

  async function grant(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    if (busy) return
    if (!chosen) {
      setError(kind === 'user' ? 'Choose a person.' : 'Choose a group.')
      document.getElementById('access-subject')?.focus()
      return
    }
    const ends = endOf(end, date)
    if (ends === undefined) {
      setError('Choose an end date in the future.')
      document.getElementById('access-date')?.focus()
      return
    }
    setBusy(true)
    setError(null)
    try {
      await grantApplicationAccess(application.id, {
        cluster_id: cluster.id,
        ...(kind === 'user' ? { user_id: chosen.id } : { group_id: chosen.id }),
        level,
        expires_at: ends?.toISOString(),
      })
      report({
        tone: 'ok',
        title: `Gave ${chosen.name} ${LEVEL_LABEL[level]}`,
        body: `${application.name} on ${cluster.name}`,
        link: AUDIT,
      })
      setSubject('')
      setEnd('never')
      setDate('')
      setLevel(startingLevel(cluster.environment))
      await onGranted()
    } catch (err) {
      setError(errorMessage(err, 'Could not give access.'))
    } finally {
      setBusy(false)
    }
  }

  return (
    <form
      onSubmit={grant}
      aria-label="Give access"
      className="flex flex-col gap-4 rounded-card border border-line-soft bg-raised/40 p-4"
    >
      <div className="flex flex-wrap items-center justify-between gap-3">
        <h3 className="text-heading text-fg">Give access</h3>
        <Segmented<SubjectType>
          ariaLabel="Give access to"
          value={kind}
          onChange={(next) => {
            setKind(next)
            setSubject('')
          }}
          options={[
            { value: 'user', label: 'Person' },
            { value: 'group', label: 'Group' },
          ]}
        />
      </div>
      {peopleError ? <Notice tone="error">{peopleError}</Notice> : null}

      <div className="grid gap-4 sm:grid-cols-2">
        {clusters.length === 1 ? (
          <div className="flex min-w-0 flex-col gap-1.5">
            <span className="label flex min-h-5 items-center">Cluster</span>
            <span className="flex min-h-9 min-w-0 flex-wrap items-center gap-2">
              <span className="min-w-0 truncate font-data text-body text-fg">{cluster.name}</span>
              <EnvironmentTag environment={cluster.environment} />
            </span>
          </div>
        ) : (
          <Field label="Cluster" htmlFor="access-cluster">
            <Select
              id="access-cluster"
              value={cluster.id}
              onChange={(event) => {
                const next = clusters.find((entry) => entry.id === Number(event.target.value))
                if (next) setClusterId(next.id)
                // Never carries a wider level from one cluster onto production.
                setLevel(startingLevel(next?.environment))
              }}
            >
              {clusters.map((entry) => (
                <option key={entry.id} value={entry.id}>
                  {entry.name}
                </option>
              ))}
            </Select>
            <span className="flex">
              <EnvironmentTag environment={cluster.environment} />
            </span>
          </Field>
        )}
        <Field label={kind === 'user' ? 'Person' : 'Group'} htmlFor="access-subject">
          <Select
            id="access-subject"
            value={chosen ? subject : ''}
            onChange={(event) => setSubject(event.target.value)}
          >
            <option value="">
              {people
                ? options.length === 0
                  ? 'None to choose'
                  : 'Choose…'
                : peopleError
                  ? 'Not available'
                  : 'Loading…'}
            </option>
            {options.map((option) => (
              <option key={option.id} value={option.id}>
                {option.label}
              </option>
            ))}
          </Select>
        </Field>
        <Field
          label="Level"
          htmlFor="access-level"
          hint={level === 'logs' ? 'Pod names, status and logs.' : 'Also workloads. Services and events with kubectl.'}
        >
          <Select
            id="access-level"
            value={level}
            onChange={(event) => setLevel(event.target.value as ApplicationLevel)}
          >
            <option value="logs">{LEVEL_LABEL.logs}</option>
            <option value="viewer">{LEVEL_LABEL.viewer}</option>
          </Select>
        </Field>
        <Field label="Ends" htmlFor="access-end">
          <Select
            id="access-end"
            value={end}
            onChange={(event) => setEnd(event.target.value as End)}
          >
            {ENDS.map((entry) => (
              <option key={entry.value} value={entry.value}>
                {entry.label}
              </option>
            ))}
          </Select>
        </Field>
        {end === 'date' ? (
          <Field label="End date" htmlFor="access-date" hint="Your local time.">
            <TextInput
              id="access-date"
              type="datetime-local"
              value={date}
              onChange={(event) => setDate(event.target.value)}
            />
          </Field>
        ) : null}
      </div>

      {held ? (
        <Notice tone="info">
          This replaces {LEVEL_LABEL[held.level]}
          {held.expires_at ? `, which ends ${formatInstant(held.expires_at)}` : ', which has no end'}.
        </Notice>
      ) : null}
      {error ? <Notice tone="error">{error}</Notice> : null}

      {/* Not disabled while it saves: that would drop the keyboard's place. */}
      <Button type="submit" variant="primary" aria-disabled={busy} className="self-start">
        {busy ? 'Saving…' : held ? 'Replace access' : 'Give access'}
      </Button>
    </form>
  )
}
