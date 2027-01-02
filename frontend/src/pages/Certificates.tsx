import { useCallback, useState } from 'react'
import { Link } from 'react-router'
import { ChevronDown, ChevronRight, CircleCheck, CircleHelp, RefreshCw, TriangleAlert } from 'lucide-react'
import { errorMessage, fetchClusterCertificates } from '../api/client'
import type { CertificateLine, Cluster, ClusterCertificates } from '../api/types'
import { AppShell } from '../components/AppShell'
import {
  Button,
  EmptyState,
  EnvironmentDot,
  Notice,
  Pill,
  Select,
  StatTile,
  Table,
  Td,
  Th,
} from '../components/primitives'
import {
  CERTIFICATE_STATES,
  byNeed,
  certificatesVerdict,
  problemSummary,
  summaryTone,
  whenText,
} from '../lib/certificates'
import { DOCS } from '../lib/docs'
import { clusterHref, namespaceQuery, resourceHref } from '../lib/navigation'
import { customResourceKey } from '../lib/resources'
import { useFleetRead } from '../lib/useFleetRead'
import { useClusters } from '../state/clusters-context'

const WINDOWS = [7, 14, 30, 60, 90]

const CERTIFICATES = customResourceKey({
  group: 'cert-manager.io',
  version: 'v1',
  plural: 'certificates',
  scope: 'namespaced',
})

/**
 * Which cert-manager certificates are about to expire, in one page.
 *
 * A certificate that renews by itself is listed and never counted as a problem:
 * every healthy 90-day certificate spends a month of each cycle "expiring", and
 * a page that says so each time is one people stop opening.
 */
export function Certificates() {
  const { clusters, loading, error } = useClusters()
  const [days, setDays] = useState(30)
  const read = useCallback((id: number) => fetchClusterCertificates(id, days), [days])
  const { answers, reading, refresh } = useFleetRead(clusters, read, String(days))
  const verdicts = clusters.map((cluster) => certificatesVerdict(answers[cluster.id]))
  const count = (wanted: string) => verdicts.filter((verdict) => verdict === wanted).length
  const shown = reading ? clusters : byNeed(clusters, answers)

  return (
    <AppShell
      title="Certificates"
      docs={DOCS.pages.certificates}
      actions={
        <>
          <Select
            aria-label="Expires within"
            className="w-40"
            value={days}
            onChange={(event) => setDays(Number(event.target.value))}
          >
            {WINDOWS.map((window) => (
              <option key={window} value={window}>
                Within {window} days
              </option>
            ))}
          </Select>
          <Button onClick={refresh} disabled={reading || clusters.length === 0}>
            <RefreshCw aria-hidden="true" className="size-4" />
            {reading && clusters.length > 0 ? 'Reading…' : 'Refresh'}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-4">
        {error ? <Notice tone="error">{error}</Notice> : null}
        {clusters.length === 0 ? (
          loading || error ? null : <EmptyState title="No clusters to show" />
        ) : (
          <>
            <Notice tone="info">Only certificates managed by cert-manager are listed here.</Notice>
            <div className="grid grid-cols-1 gap-4 sm:grid-cols-3">
              <StatTile
                icon={TriangleAlert}
                label="Need attention"
                value={count('problem')}
                tone={count('problem') > 0 ? 'warn' : 'neutral'}
              />
              <StatTile icon={CircleHelp} label="Unknown" value={count('unknown')} />
              <StatTile
                icon={CircleCheck}
                label="Clear"
                value={count('clear')}
                sub={count('none') > 0 ? `${count('none')} without certificates` : undefined}
              />
            </div>
            <section className="card overflow-hidden">
              <Table>
                <thead>
                  <tr>
                    <Th className="w-[40%]">Cluster</Th>
                    <Th className="w-[25%]">Expires</Th>
                    <Th className="w-[35%]">State</Th>
                  </tr>
                </thead>
                {shown.map((cluster) => (
                  <ClusterLines key={cluster.id} cluster={cluster} answer={answers[cluster.id]} />
                ))}
              </Table>
            </section>
          </>
        )}
      </div>
    </AppShell>
  )
}

function ClusterLines({
  cluster,
  answer,
}: {
  cluster: Cluster
  answer: PromiseSettledResult<ClusterCertificates> | undefined
}) {
  const [open, setOpen] = useState(false)
  const read = answer?.status === 'fulfilled' && answer.value.available ? answer.value : null
  const named = read !== null && read.items.length > 0
  const Chevron = open ? ChevronDown : ChevronRight
  const more = read ? read.total - (read.counts.fine ?? 0) - read.items.length : 0

  return (
    <tbody>
      <tr className="border-t border-line-soft align-top">
        <Td>
          <span className="flex min-w-0 items-center gap-2">
            {named ? (
              <button
                type="button"
                aria-expanded={open}
                aria-label={`Certificates on ${cluster.name}`}
                onClick={() => setOpen((current) => !current)}
                className="-ml-1 grid size-6 shrink-0 cursor-pointer place-items-center rounded-control text-muted hover:bg-raised hover:text-fg"
              >
                <Chevron aria-hidden="true" className="size-4" />
              </button>
            ) : null}
            <EnvironmentDot environment={cluster.environment} />
            <Link to={clusterHref(cluster)} className="truncate font-data text-body text-fg hover:text-accent">
              {cluster.name}
            </Link>
          </span>
          {answer?.status === 'fulfilled' && answer.value.scoped ? (
            <span className="mt-1 block text-meta text-faint">Your namespaces only</span>
          ) : null}
        </Td>
        <td colSpan={2} className="px-5 py-3">
          <Verdict answer={answer} />
        </td>
      </tr>
      {open && read
        ? read.items.map((line) => <Line key={`${line.namespace}/${line.name}`} cluster={cluster} line={line} />)
        : null}
      {open && more > 0 ? (
        <tr className="bg-sunken">
          <td colSpan={3} className="px-5 py-3 text-meta text-faint">
            {more} more
          </td>
        </tr>
      ) : null}
    </tbody>
  )
}

function Verdict({ answer }: { answer: PromiseSettledResult<ClusterCertificates> | undefined }) {
  if (!answer) return <span className="text-meta text-faint">Reading…</span>
  if (answer.status === 'rejected') {
    return <State tone="idle" text="Unknown" note={errorMessage(answer.reason, 'The cluster could not be read.')} />
  }
  const { value } = answer
  const partial = value.truncated ? `Only the first ${value.total} were read` : undefined
  const renewing = value.counts.renews ?? 0
  const renews =
    renewing > 0 ? `${renewing} ${renewing === 1 ? 'renews by itself' : 'renew by themselves'}` : undefined
  switch (certificatesVerdict(answer)) {
    case 'unknown':
      return <State tone="idle" text="Unknown" note={value.available ? partial : value.reason} />
    case 'problem':
      return <State tone={summaryTone(value)} text={problemSummary(value)} note={partial ?? renews} />
    case 'none':
      return <State tone="idle" text="No certificates" />
    default:
      return <State tone="ok" text="None expiring" note={renews} />
  }
}

function State({ tone, text, note }: { tone: Parameters<typeof Pill>[0]['tone']; text: string; note?: string }) {
  return (
    <>
      <Pill tone={tone}>{text}</Pill>
      {note ? <span className="mt-1 block text-meta text-muted [overflow-wrap:anywhere]">{note}</span> : null}
    </>
  )
}

function renewalText({ renewal_time: renewal, not_after: expiry }: CertificateLine): string | undefined {
  if (!expiry) return undefined
  if (!renewal || renewal >= expiry) return 'No renewal is planned before it expires'
  return `Renewal ${new Date(renewal).getTime() > Date.now() ? 'planned' : 'was due'} ${whenText(renewal)}`
}

function Line({ cluster, line }: { cluster: Cluster; line: CertificateLine }) {
  const state = CERTIFICATE_STATES[line.state]
  const others = line.name_count - line.names.length
  return (
    <tr className="bg-sunken align-top">
      <Td>
        <Link
          to={resourceHref(cluster.id, CERTIFICATES, namespaceQuery(line.namespace))}
          className="font-data text-body text-fg [overflow-wrap:anywhere] hover:text-accent hover:underline"
        >
          {line.namespace}/{line.name}
        </Link>
        <span className="mt-1 block text-meta text-muted [overflow-wrap:anywhere]">
          {line.names.join(', ')}
          {others > 0 ? ` and ${others} more` : ''}
        </span>
      </Td>
      <Td>
        {line.not_after ? (
          <>
            <span className="text-body text-fg">{whenText(line.not_after)}</span>
            <span className="mt-1 block text-meta text-muted">{new Date(line.not_after).toLocaleString()}</span>
          </>
        ) : (
          <span className="text-body text-muted">Never issued</span>
        )}
      </Td>
      <Td>
        <State
          tone={state.tone}
          text={state.label}
          note={line.message || renewalText(line)}
        />
      </Td>
    </tr>
  )
}
