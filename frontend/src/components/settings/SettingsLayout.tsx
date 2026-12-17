import { useEffect, useState } from 'react'
import type { ReactNode } from 'react'
import { TriangleAlert } from 'lucide-react'
import { Link } from 'react-router'
import { fetchDeploymentPosture } from '../../api/client'
import type { DocTarget } from '../../lib/docs'
import { AppShell } from '../AppShell'

/**
 * The shared frame every settings page renders through: one column at a reading
 * width, its actions in the header.
 *
 * There is no second column restating what is in force. A field shows its
 * default as its placeholder and an override as its value, which is the same
 * answer in the place somebody is already looking.
 */
export function SettingsLayout({
  title,
  info,
  actions,
  docs,
  attention = false,
  children,
}: {
  title: string
  /** Only what changes what somebody types here, in a sentence. */
  info?: ReactNode
  /** The manual's page for this group, linked beside the title. */
  docs?: DocTarget
  actions?: ReactNode
  /** Counts what the Deployment page warns about. One page carries it. */
  attention?: boolean
  children: ReactNode
}) {
  return (
    <AppShell
      title={title}
      info={info}
      docs={docs}
      parent={{ label: 'Settings', to: '/admin/settings/general' }}
      actions={actions}
    >
      <div className="flex min-w-0 max-w-5xl flex-col gap-4">
        {attention ? <DeploymentAttention /> : null}
        {children}
      </div>
    </AppShell>
  )
}

/**
 * How many things the Deployment page warns about, on the page settings open
 * on: a self-signed certificate or an unencrypted recording directory is found
 * by nobody who has to go looking for it.
 *
 * A failure to read it draws nothing. A settings page must not fail to render
 * because a prompt could not be resolved.
 */
function DeploymentAttention() {
  const [attention, setAttention] = useState(0)

  useEffect(() => {
    let live = true
    void fetchDeploymentPosture()
      .then((posture) => {
        if (live) setAttention(posture.attention)
      })
      .catch(() => undefined)
    return () => {
      live = false
    }
  }, [])

  if (attention === 0) return null

  return (
    <Link
      to="/admin/settings/deployment"
      className="flex items-start gap-2 rounded-card border border-warn/40 bg-warn-soft p-3 text-body text-warn transition-colors hover:border-warn/70"
    >
      <TriangleAlert aria-hidden="true" className="mt-px size-4 shrink-0" />
      <span>
        {attention} {attention === 1 ? 'warning' : 'warnings'} about this deployment
      </span>
    </Link>
  )
}
