import { useState } from 'react'
import type { ReactNode } from 'react'
import { Pencil, Plus, Trash2, UsersRound } from 'lucide-react'
import { deleteApplication, errorMessage, fetchApplications } from '../api/client'
import type { Application } from '../api/types'
import { AppShell } from '../components/AppShell'
import { ApplicationAccessSheet } from '../components/applications/ApplicationAccessSheet'
import { ApplicationSheet } from '../components/applications/ApplicationSheet'
import { UnownedPanel } from '../components/applications/UnownedPanel'
import {
  Button,
  EmptyState,
  EnvironmentTag,
  IconButton,
  Notice,
  Panel,
  Tabs,
} from '../components/primitives'
import { applicationClusters, describeTarget } from '../lib/applications'
import { useCachedQuery } from '../lib/query'
import { useUrlText } from '../lib/urlState'
import { useClusters } from '../state/clusters-context'
import { useConfirm } from '../state/confirm-context'
import { useResult } from '../state/result-context'

type View = 'applications' | 'unowned'

/** Which sheet is open, and over which application. Null is a new one. It is held
    as it was opened, so a failed re-read of the list cannot close the sheet. */
type Open =
  | { sheet: 'edit'; application: Application | null }
  | { sheet: 'access'; application: Application; created?: boolean }

/**
 * Applications, for administrators: the Helm releases and other objects that make one up,
 * who may reach it, and what in a namespace belongs to none.
 */
export function Applications() {
  const { clusters } = useClusters()
  const confirm = useConfirm()
  const report = useResult()
  const [asked, setView] = useUrlText('view', 'applications')
  const view: View = asked === 'unowned' ? 'unowned' : 'applications'
  const { data, error, loading, refresh } = useCachedQuery('applications', fetchApplications)
  const [open, setOpen] = useState<Open | null>(null)
  const [busy, setBusy] = useState<number | null>(null)
  const [failure, setFailure] = useState<string | null>(null)

  const applications = data ?? []

  async function remove(application: Application) {
    const names = applicationClusters(application).map((cluster) => cluster.name)
    const agreed = await confirm({
      eyebrow: names.join(', ') || 'Application',
      title: `Delete ${application.name}?`,
      body: `Everyone loses the access they hold through ${application.name}. Nothing is changed in the cluster.`,
      confirmLabel: 'Delete',
      tone: 'danger',
    })
    if (!agreed) return
    setBusy(application.id)
    setFailure(null)
    try {
      await deleteApplication(application.id)
      report({
        tone: 'ok',
        title: `Deleted ${application.name}`,
        link: { to: '/admin/audit', label: 'See it in the audit trail' },
      })
      await refresh()
    } catch (err) {
      setFailure(errorMessage(err, `Could not delete ${application.name}.`))
    } finally {
      setBusy(null)
    }
  }

  const create = (
    <Button variant="primary" onClick={() => setOpen({ sheet: 'edit', application: null })}>
      <Plus aria-hidden="true" className="size-4" />
      Create application
    </Button>
  )

  return (
    <AppShell
      title="Applications"
      info="An application is Helm releases and other objects. People given access to it see its pods and nothing else in the namespace."
      actions={create}
    >
      <div className="flex min-w-0 flex-col gap-4">
        <Tabs<View>
          ariaLabel="Applications"
          value={view}
          onChange={setView}
          options={[
            { value: 'applications', label: 'Applications', count: data?.length },
            { value: 'unowned', label: 'Not in an application' },
          ]}
        />

        {view === 'unowned' ? (
          <UnownedPanel clusters={clusters} />
        ) : (
          <>
            {error ? (
              <Notice tone="error">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <span>{errorMessage(error, 'Could not load applications.')}</span>
                  <Button size="sm" onClick={() => void refresh()}>
                    Try again
                  </Button>
                </div>
              </Notice>
            ) : null}
            {failure ? <Notice tone="error">{failure}</Notice> : null}
            {loading ? <p className="text-body text-muted">Loading…</p> : null}
            {data?.length === 0 ? (
              <div className="card">
                <EmptyState title="No applications yet" action={create} />
              </div>
            ) : null}
            {applications.length > 0 ? (
              <div className="grid items-start gap-4 xl:grid-cols-2">
                {applications.map((application) => (
                  <ApplicationPanel
                    key={application.id}
                    application={application}
                    busy={busy === application.id}
                    onAccess={() => setOpen({ sheet: 'access', application })}
                    onEdit={() => setOpen({ sheet: 'edit', application })}
                    onDelete={() => void remove(application)}
                  />
                ))}
              </div>
            ) : null}
          </>
        )}
      </div>

      {open?.sheet === 'edit' ? (
        <ApplicationSheet
          application={open.application}
          clusters={clusters}
          onClose={() => setOpen(null)}
          onChanged={() => void refresh()}
          onCreated={(application) => setOpen({ sheet: 'access', application, created: true })}
        />
      ) : null}
      {open?.sheet === 'access' ? (
        <ApplicationAccessSheet
          application={open.application}
          created={open.created}
          onClose={() => setOpen(null)}
          onChanged={() => void refresh()}
        />
      ) : null}
    </AppShell>
  )
}

function ApplicationPanel({
  application,
  busy,
  onAccess,
  onEdit,
  onDelete,
}: {
  application: Application
  busy: boolean
  onAccess: () => void
  onEdit: () => void
  onDelete: () => void
}) {
  const { name, description, targets, access_count: count } = application
  return (
    <Panel
      title={name}
      actions={
        <>
          {/* With nobody to list, the way in is the one in the card. */}
          {count > 0 ? (
            <Button size="sm" onClick={onAccess} disabled={busy}>
              <UsersRound aria-hidden="true" className="size-3.5" />
              Access: {count}{' '}
              <span className="sr-only">for {name}</span>
            </Button>
          ) : null}
          <IconButton label={`Edit ${name}`} onClick={onEdit} disabled={busy}>
            <Pencil aria-hidden="true" className="size-3.5" />
          </IconButton>
          <IconButton label={`Delete ${name}`} tone="danger" onClick={onDelete} disabled={busy}>
            <Trash2 aria-hidden="true" className="size-3.5" />
          </IconButton>
        </>
      }
    >
      {description ? (
        <p className="border-b border-line-soft px-5 py-3 text-body text-muted">{description}</p>
      ) : null}
      {targets.length === 0 ? (
        <Missing says="Nothing is included yet.">
          <Button size="sm" onClick={onEdit} disabled={busy}>
            <Plus aria-hidden="true" className="size-3.5" />
            Choose what to include{' '}
            <span className="sr-only">in {name}</span>
          </Button>
        </Missing>
      ) : (
        <ul>
          {targets.map((target) => (
            <li
              key={target.id}
              className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line-soft px-5 py-2.5 last:border-0"
            >
              <span className="min-w-0 flex-1">
                <span className="block font-data text-body font-medium text-fg [overflow-wrap:anywhere]">
                  {describeTarget(target).name}
                </span>
                <span className="block text-meta text-muted">
                  {describeTarget(target).type} · {target.cluster_name} · {target.namespace}
                </span>
              </span>
              <EnvironmentTag environment={target.environment} />
            </li>
          ))}
        </ul>
      )}
      {targets.length > 0 && count === 0 ? (
        <Missing says="Nobody has access yet.">
          <Button size="sm" onClick={onAccess} disabled={busy}>
            <UsersRound aria-hidden="true" className="size-3.5" />
            Give access{' '}
            <span className="sr-only">to {name}</span>
          </Button>
        </Missing>
      ) : null}
    </Panel>
  )
}

/** What an application still lacks before anybody can use it, and the button for it. */
function Missing({ says, children }: { says: string; children: ReactNode }) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 border-t border-line-soft px-5 py-3 first:border-t-0">
      <p className="text-body text-warn">{says}</p>
      {children}
    </div>
  )
}
