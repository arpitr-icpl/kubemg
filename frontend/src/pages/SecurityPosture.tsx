import { useMemo, useState } from 'react'
import type { FormEvent } from 'react'
import { Link, useParams, useSearchParams } from 'react-router'
import { CheckCircle2, Download, RefreshCw, Undo2 } from 'lucide-react'
import {
  acknowledgePostureFinding,
  errorMessage,
  fetchNamespaces,
  fetchClusterPosture,
  unacknowledgePostureFinding,
} from '../api/client'
import type { PostureFinding } from '../api/types'
import { holdsEdit } from '../lib/access'
import { DOCS } from '../lib/docs'
import { AppShell } from '../components/AppShell'
import { ClusterUnavailable } from '../components/ClusterUnavailable'
import { SEVERITY_STYLE, SeverityStrip, SeverityTag } from '../components/SeverityStrip'
import {
  Age,
  Button,
  Dialog,
  Field,
  Notice,
  Pill,
  SearchInput,
  Segmented,
  Select,
  TextArea,
} from '../components/primitives'
import { TableSkeleton } from '../components/SkeletonLoader'
import { useUrlFlag, useUrlText } from '../lib/urlState'
import type { PostureFilter, PostureGrouping, PostureSeverity } from '../lib/posture'
import {
  RULE_LINE,
  filterFindings,
  groupFindings,
  postureCsv,
  postureCsvFilename,
  severityDistribution,
  severityOf,
} from '../lib/posture'
import { ALL_NAMESPACES } from '../lib/resources'
import { queryKey, useCachedQuery } from '../lib/query'
import { useClusters } from '../state/clusters-context'

/**
 * Workload security posture, derived from what Explore already reads.
 *
 * Every finding here is a fact the manifest already declares — a privileged
 * container, a hostPath mount, a namespace with no NetworkPolicy — read
 * through the same agent tunnel and the same grant as everything else in
 * Explore. **This is not a vulnerability scanner**: KubeMG holds no image
 * registry credential and no CVE feed, and nothing here looks inside a
 * container image. An image's known vulnerabilities belong to whatever already
 * scans your registry — if this cluster has registered one (see the cluster's
 * consoles), a finding's image links there; otherwise it is named as plain
 * text rather than a guess.
 *
 * Findings are ordered by what they **permit**, not by how many fired — a
 * container missing a memory limit sorts well below one running privileged
 * with hostPID, regardless of which namespace has more of either.
 *
 * "Opens the object" here means what EventsTimeline's equivalent link already
 * means: a jump into Explore, filtered to the namespace the object lives in,
 * with the resource kind selected. It does not scroll to the specific field —
 * Explore's drawer has no such anchor — so the finding names the field in its
 * own text instead of implying a highlight that is not there.
 *
 * Four of the seven rules are named Kubernetes Pod Security Standards
 * controls; three are not, and PSS does not address what they check at all.
 * `PSSBadge` renders that distinction on every finding rather than only on
 * the ones that cite something, on the same principle `non_goal_notice`
 * already establishes for the whole page: a reader must be told what is
 * *not* being claimed, not just what is. `pss_notice` and `pss_unchecked`
 * carry the coarser version of the same statement — this checks four
 * controls, not the two profiles — in a Notice next to the existing
 * non-goal one, never folded into it, since the two are separate claims.
 */

const NS_PARAM = 'ns'

const KIND_TO_RESOURCE: Record<string, string> = {
  Pod: 'pods',
  Deployment: 'deployments',
  StatefulSet: 'statefulsets',
  DaemonSet: 'daemonsets',
}

const SEVERITIES: PostureSeverity[] = ['critical', 'high', 'medium', 'low']

export function SecurityPosture() {
  const { clusters, loading: clustersLoading } = useClusters()
  const params = useParams<{ id: string }>()
  const clusterId = Number(params.id)

  const [searchParams, setSearchParams] = useSearchParams()
  const namespace = searchParams.get(NS_PARAM) ?? ALL_NAMESPACES

  const reachable = useMemo(
    () => clusters.filter((entry) => entry.connection_mode === 'agent' && entry.agent_attached),
    [clusters],
  )
  const cluster = reachable.find((entry) => entry.id === clusterId) ?? null
  const unreachable = cluster ? null : (clusters.find((entry) => entry.id === clusterId) ?? null)

  const namespaces = useCachedQuery(
    cluster ? queryKey('namespaces', cluster.id) : null,
    () => fetchNamespaces(cluster!.id),
  )

  const scanKey = cluster ? queryKey('posture', cluster.id, namespace) : null
  const scan = useCachedQuery(scanKey, async () => {
    if (!cluster) throw new Error('no cluster is selected')
    return fetchClusterPosture(cluster.id, namespace)
  })

  const [acking, setAcking] = useState<PostureFinding | null>(null)
  // The filter and the grouping live in the address, so a link opens on the
  // same findings (see lib/urlState). The setter keeps the object shape the
  // derivations below take.
  const [severityParam, setSeverityParam] = useUrlText('severity')
  const [showAcknowledged, setShowAcknowledged] = useUrlFlag('acknowledged')
  const [searchParam, setSearchParam] = useUrlText('q')
  const filter = useMemo<PostureFilter>(
    () => ({
      severity: SEVERITIES.includes(severityParam as PostureSeverity)
        ? (severityParam as PostureSeverity)
        : null,
      showAcknowledged,
      search: searchParam,
    }),
    [severityParam, showAcknowledged, searchParam],
  )
  const setFilter = (update: (current: PostureFilter) => PostureFilter) => {
    const next = update(filter)
    if (next.severity !== filter.severity) setSeverityParam(next.severity ?? '')
    if (next.showAcknowledged !== filter.showAcknowledged) setShowAcknowledged(next.showAcknowledged)
    if (next.search !== filter.search) setSearchParam(next.search)
  }
  const [groupingParam, setGroupingParam] = useUrlText('group', 'rule')
  const grouping = groupingParam as PostureGrouping
  const setGrouping = (next: PostureGrouping) => setGroupingParam(next)

  /* Every derivation below is a hook, so all of them run before the early
     return for an unreachable cluster — a `useMemo` after a conditional return
     is a different hook order on the two paths, which React cannot survive. */
  const loaded = scan.data
  const findings = useMemo(() => loaded?.findings ?? [], [loaded])
  const distribution = useMemo(() => severityDistribution(findings), [findings])
  const visible = useMemo(() => filterFindings(findings, filter), [findings, filter])
  const groups = useMemo(() => groupFindings(visible, grouping), [visible, grouping])

  function setNamespace(value: string) {
    setSearchParams(
      (previous) => {
        const next = new URLSearchParams(previous)
        next.set(NS_PARAM, value)
        return next
      },
      { replace: true },
    )
  }

  if (!clustersLoading && !cluster) {
    return (
      <AppShell title="Security posture">
        <ClusterUnavailable cluster={unreachable} />
      </AppShell>
    )
  }

  const loading = scan.loading || scan.revalidating
  const unacknowledged = findings.filter((f) => !f.acknowledged).length

  /* The export is built here, in the browser, from the rows in front of the
     reader — filtering included. That is a deliberate departure from the audit
     trail's export, which is a server route: the trail is a table this server
     owns and re-reading it is free, whereas a posture scan is a live read of a
     cluster across every granted namespace through the tunnel. A server-side
     export would scan the cluster a second time to produce a file, which costs
     the customer's API server twice for one answer and could disagree with the
     screen it came off, because the cluster moves. An export that does not match
     what was on screen is not evidence. */
  function exportCsv() {
    if (!cluster) return
    const blob = new Blob([postureCsv(visible)], { type: 'text/csv;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = postureCsvFilename(cluster.name, namespace, new Date())
    link.click()
    URL.revokeObjectURL(url)
  }

  return (
    <AppShell
      title="Security posture"
      docs={DOCS.pages.security}
      info="Read from workload manifests. Images are not scanned."
      scope={
        cluster ? (
          <div className="w-56">
            <Select
              aria-label="Namespace"
              size="sm"
              value={namespace}
              disabled={namespaces.data === undefined}
              onChange={(event) => setNamespace(event.target.value)}
            >
              <option value={ALL_NAMESPACES}>
                {namespaces.data?.scoped ? 'All granted namespaces' : 'All namespaces'}
              </option>
              {(namespaces.data?.namespaces ?? []).map((entry) => (
                <option key={entry.name} value={entry.name}>
                  {entry.name}
                </option>
              ))}
            </Select>
          </div>
        ) : undefined
      }
      actions={
        <Button onClick={() => void scan.refresh()} disabled={loading}>
          <RefreshCw aria-hidden="true" className={`size-4 ${loading ? 'animate-spin' : ''}`} />
          Refresh
        </Button>
      }
    >
      <div className="flex min-w-0 flex-col gap-4">
        {scan.error ? (
          <Notice tone="error">{errorMessage(scan.error, 'Could not read this cluster’s posture.')}</Notice>
        ) : null}

        {loaded?.unavailable?.length ? (
          <Notice tone="warn">
            This list is partial. Could not read:{' '}
            {loaded.unavailable.map((gap) => `${gap.resource} (${gap.reason})`).join('; ')}
          </Notice>
        ) : null}

        {loaded?.truncated || loaded?.findings_capped ? (
          <Notice tone="warn">
            This list is partial. Pick one namespace for a complete scan.
          </Notice>
        ) : null}

        {/* What the cluster looks like, before what to do about it. The bands
            double as the severity filter: a distribution nobody can act on is a
            decoration, and the row a reader wants after seeing "3 critical" is
            those three. */}
        {findings.length > 0 ? (
          <SeverityStrip
            distribution={distribution}
            selected={filter.severity}
            onSelect={(severity) =>
              setFilter((current) => ({
                ...current,
                severity: current.severity === severity ? null : severity,
              }))
            }
          />
        ) : null}

        <div className="card min-w-0 overflow-hidden">
          <div className="flex flex-wrap items-center gap-3 border-b border-line-soft px-5 pt-4 pb-3.5">
            <h2 className="text-heading text-fg">
              {visible.length === findings.length
                ? `${findings.length} ${findings.length === 1 ? 'finding' : 'findings'}`
                : `${visible.length} of ${findings.length} findings`}
            </h2>
            {unacknowledged > 0 ? (
              <Pill tone="warn">{unacknowledged} unacknowledged</Pill>
            ) : findings.length > 0 ? (
              <Pill tone="ok">all acknowledged</Pill>
            ) : null}
            {loading ? <span className="text-meta text-muted">Loading…</span> : null}

            <div className="ml-auto flex flex-wrap items-center gap-2">
              <SearchInput
                value={filter.search}
                onChange={(search) => setFilter((current) => ({ ...current, search }))}
                label="Filter findings"
                placeholder="Object, namespace, rule or field…"
              />
              <Segmented<PostureGrouping>
                ariaLabel="Group findings"
                value={grouping}
                onChange={setGrouping}
                options={[
                  { value: 'rule', label: 'Rule' },
                  { value: 'severity', label: 'Severity' },
                  { value: 'namespace', label: 'Namespace' },
                ]}
              />
              {/* A filter rather than a deletion: an acknowledged finding is a
                  decision somebody recorded with a reason, and it stays
                  reviewable. It is off by default because the work is what is
                  left. */}
              <label className="flex shrink-0 items-center gap-1.5 text-meta text-muted">
                <input
                  type="checkbox"
                  checked={filter.showAcknowledged}
                  onChange={(event) =>
                    setFilter((current) => ({ ...current, showAcknowledged: event.target.checked }))
                  }
                  className="size-3.5 accent-[var(--deck-accent-fill)]"
                />
                Acknowledged
              </label>
              <Button size="sm" onClick={exportCsv} disabled={visible.length === 0}>
                <Download aria-hidden="true" className="size-3.5" />
                Export
              </Button>
            </div>
          </div>

          {loading && !loaded ? <TableSkeleton columns={4} rows={8} label="Reading posture" /> : null}

          {!loading && loaded && findings.length === 0 ? (
            <p className="px-4 py-10 text-center text-body text-muted">
              No findings
            </p>
          ) : null}

          {findings.length > 0 && visible.length === 0 ? (
            <p className="px-4 py-10 text-center text-body text-muted">
              Nothing matches this filter
            </p>
          ) : null}

          {groups.map((group) => (
            <section key={group.key}>
              {group.label ? (
                <h3 className="flex flex-wrap items-center gap-x-2 gap-y-1 border-b border-line-soft bg-raised px-4 py-1.5">
                  {grouping === 'severity' ? (
                    <SeverityTag severity={group.key as PostureSeverity} />
                  ) : (
                    <span className="min-w-0 truncate font-data text-body text-fg">
                      {group.label}
                    </span>
                  )}
                  <span className="font-data text-meta text-faint">{group.findings.length}</span>
                  {grouping === 'rule' ? (
                    <>
                      <span className="text-meta text-muted max-sm:order-last max-sm:w-full">
                        {RULE_LINE[group.findings[0].rule]}
                      </span>
                      <span className="sm:ml-auto">
                        <PSSBadge finding={group.findings[0]} />
                      </span>
                    </>
                  ) : null}
                </h3>
              ) : null}
              <ul className="divide-y divide-line-soft">
                {group.findings.map((finding, i) => (
                  <FindingRow
                    key={`${finding.kind}/${finding.namespace ?? ''}/${finding.name}/${finding.rule}/${finding.container ?? ''}/${i}`}
                    clusterId={cluster!.id}
                    finding={finding}
                    writable={holdsEdit(cluster!, finding.namespace)}
                    titled={grouping !== 'rule'}
                    onAcknowledge={() => setAcking(finding)}
                    onUnacknowledge={async () => {
                      await unacknowledgePostureFinding(cluster!.id, finding)
                      await scan.refresh()
                    }}
                  />
                ))}
              </ul>
            </section>
          ))}
        </div>
      </div>

      {acking ? (
        <AcknowledgeSheet
          clusterId={cluster!.id}
          finding={acking}
          onClose={() => setAcking(null)}
          onSaved={async () => {
            setAcking(null)
            await scan.refresh()
          }}
        />
      ) : null}
    </AppShell>
  )
}

/**
 * PSSBadge renders a finding's Pod Security Standards classification —
 * `pss_covered` decides which of the two mutually exclusive shapes to show,
 * never the presence of `pss_profile`/`pss_note` themselves, so this can
 * never render a covered finding as uncovered or the reverse. A covered
 * finding names its profile and control; an uncovered one says so plainly,
 * with the reason in its title tooltip rather than inline, on the same
 * pattern ClusterState already uses for a status message that is secondary
 * to the pill's own label.
 */
function PSSBadge({ finding }: { finding: PostureFinding }) {
  if (finding.pss_covered) {
    return (
      <Pill tone={finding.pss_profile === 'restricted' ? 'accent' : 'idle'} title={finding.pss_control}>
        PSS {finding.pss_profile} · {finding.pss_control}
      </Pill>
    )
  }
  return (
    <Pill tone="idle" dot={false} title={finding.pss_note}>
      Not a PSS control
    </Pill>
  )
}

/** One finding: what it permits, what field produced it, and where it is. */
function FindingRow({
  clusterId,
  finding,
  writable,
  titled,
  onAcknowledge,
  onUnacknowledge,
}: {
  clusterId: number
  finding: PostureFinding
  /** Whether the row names its rule, or the group heading already has. */
  /** Whether the person's role in the finding's namespace may acknowledge it. */
  writable: boolean
  titled: boolean
  onAcknowledge: () => void
  onUnacknowledge: () => Promise<void>
}) {
  const resource = KIND_TO_RESOURCE[finding.kind]
  const [busy, setBusy] = useState(false)

  return (
    <li className="defer-row flex flex-wrap items-center gap-3 px-5 py-2.5 [contain-intrinsic-size:auto_52px]">
      {/* The stripe carries the severity, where the old dot carried only
          "acknowledged or not" — every unacknowledged finding was the same red,
          which is what made 36 rows read as one undifferentiated wall. An
          acknowledged row keeps its band and loses its saturation: the finding
          is no less severe for having been accepted, and drawing it as though it
          were would hide what somebody signed off on. */}
      <span
        aria-hidden="true"
        title={SEVERITY_STYLE[severityOf(finding)].label}
        className={`h-6 w-1 shrink-0 rounded-full ${SEVERITY_STYLE[severityOf(finding)].bar} ${
          finding.acknowledged ? 'opacity-30' : ''
        }`}
      />

      <div className="min-w-0 flex-1" title={finding.message}>
        <div className="flex flex-wrap items-baseline gap-x-2">
          {resource ? (
            <Link
              to={`/clusters/${clusterId}/explore/${resource}${
                finding.namespace ? `?ns=${encodeURIComponent(finding.namespace)}` : ''
              }`}
              className="truncate font-data text-body font-medium text-fg hover:text-accent"
            >
              {finding.namespace ? <span className="text-faint">{finding.namespace}/</span> : null}
              {finding.name}
            </Link>
          ) : (
            <span className="truncate font-data text-body font-medium text-fg">{finding.name}</span>
          )}
          <span className="text-meta text-faint">{finding.kind}</span>
          {finding.container ? (
            <span className="font-data text-meta text-faint">{finding.container}</span>
          ) : null}
          {titled ? <span className="text-meta text-muted">{finding.title}</span> : null}
          {finding.acknowledged ? <Pill tone="idle">Acknowledged</Pill> : null}
        </div>

        {finding.acknowledged ? (
          <p className="mt-0.5 text-meta text-muted">
            {finding.ack_by} - {finding.ack_reason}
            {finding.ack_at ? <> · <Age iso={finding.ack_at} /></> : null}
          </p>
        ) : null}
      </div>

      <div className="shrink-0">
        {!writable ? null : finding.acknowledged ? (
          <Button
            size="sm"
            disabled={busy}
            onClick={async () => {
              setBusy(true)
              try {
                await onUnacknowledge()
              } finally {
                setBusy(false)
              }
            }}
          >
            <Undo2 aria-hidden="true" className="size-3.5" />
            Unacknowledge
          </Button>
        ) : (
          <Button size="sm" onClick={onAcknowledge}>
            <CheckCircle2 aria-hidden="true" className="size-3.5" />
            Acknowledge
          </Button>
        )}
      </div>
    </li>
  )
}

/** The acknowledgement form: a finding trips a rule on purpose, and this is
    the way to say so — with a reason, since that is what makes it an
    audit-able decision rather than a mute button. */
function AcknowledgeSheet({
  clusterId,
  finding,
  onClose,
  onSaved,
}: {
  clusterId: number
  finding: PostureFinding
  onClose: () => void
  onSaved: () => Promise<void>
}) {
  const [reason, setReason] = useState('')
  const [saving, setSaving] = useState(false)
  const [error, setError] = useState<string | null>(null)

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    setSaving(true)
    try {
      await acknowledgePostureFinding(clusterId, finding, reason.trim())
      setError(null)
      await onSaved()
    } catch (err) {
      setError(errorMessage(err, 'Could not save that acknowledgement.'))
    } finally {
      setSaving(false)
    }
  }

  return (
    <Dialog
      title="Acknowledge this finding"
      subject={`${finding.namespace ? `${finding.namespace}/` : ''}${finding.name}`}
      onClose={onClose}
      footer={
        <>
          <Button type="button" variant="ghost" pill onClick={onClose}>
            Cancel
          </Button>
          <Button
            type="submit"
            form="ack-form"
            variant="primary"
            pill
            disabled={saving || reason.trim() === ''}
          >
            {saving ? 'Saving…' : 'Acknowledge'}
          </Button>
        </>
      }
    >
      <form id="ack-form" onSubmit={submit} className="flex flex-col gap-3">
        <p>
          {finding.title}. The finding stays on every future scan, marked as acknowledged with your
          name and this reason - it does not disappear.
        </p>

        {error ? <Notice tone="error">{error}</Notice> : null}

        <Field label="Reason" htmlFor="ack-reason" hint="Why this is here on purpose.">
          <TextArea
            id="ack-reason"
            name="ack-reason"
            prose
            rows={3}
            value={reason}
            onChange={(event) => setReason(event.target.value)}
            placeholder="e.g. runs privileged on purpose to drive the hardware test rig…"
            data-autofocus
          />
        </Field>
      </form>
    </Dialog>
  )
}
