import { useState } from 'react'
import { Link, useParams } from 'react-router'
import { Coins, Cpu, HardDrive, MemoryStick, Network, RefreshCw } from 'lucide-react'
import { errorMessage, fetchClusterWaste } from '../api/client'
import {
  WASTE_SPANS,
  type ClusterWaste,
  type ReservedNamespace,
  type WasteContainer,
  type WasteDimension,
  type WasteSpan,
  type WasteWorkload,
} from '../api/waste'
import { DOCS } from '../lib/docs'
import { AppShell } from '../components/AppShell'
import { ClusterUnavailable } from '../components/ClusterUnavailable'
import { CostRatesSheet } from '../components/CostRatesSheet'
import {
  Age,
  Button,
  CodeBlock,
  DetailList,
  Notice,
  Pill,
  Row,
  Segmented,
  Sheet,
  StatTile,
  Table,
  Td,
  Tabs,
  Th,
} from '../components/primitives'
import { TableSkeleton } from '../components/SkeletonLoader'
import { clusterPageHref } from '../lib/navigation'
import { queryKey, useCachedQuery } from '../lib/query'
import { formatCPU, formatMemory } from '../lib/units'
import {
  BALANCER_STATE_LABEL,
  VOLUME_STATE_LABEL,
  formatMoney,
  rateLines,
  rightsizingCommand,
  rightsizingPatch,
  volumeExplanation,
  wasteCostSentence,
} from '../lib/waste'
import { useAuth } from '../state/auth-context'
import { useUrlText } from '../lib/urlState'
import { useClusters } from '../state/clusters-context'

/**
 * What a cluster reserves, what that costs, and what it does not use.
 *
 * **Reserved** comes first: every placed pod's requests, by namespace and
 * workload — exact, and answered with or without history. Then the waste.
 * Capacity says a node is mostly reserved and half idle; this says whose
 * reservation it is. Three readings, each answerable on its own:
 *
 *   - **workloads** whose containers request well past what they used over a
 *     window, sized from the cluster's metrics datasource — the one reading
 *     that needs history, and that says so when there is none;
 *   - **storage** no running pod mounts, and volumes left released or unbound;
 *   - **load balancers** with no ready endpoint behind them.
 *
 * **It recommends and never writes.** The change is shown as a patch for the
 * operator to apply where the manifest is kept; a button here would be undone
 * by the next sync of any workload a GitOps tool manages. **Money appears only
 * at the cluster's own rates**, set by an admin: a price is a property of
 * somebody's contract, not of the cluster, so without rates the page speaks in
 * cores and bytes, and a category without its rate is left out by name.
 *
 * Not live: a 30-day history read is the most expensive question KubeMG asks a
 * metrics backend, so it is asked when the page opens or Refresh is pressed,
 * never on a tick.
 */

const WINDOW_KEY = 'kubemg.waste.window'

function storedSpan(): WasteSpan {
  try {
    const stored = window.localStorage.getItem(WINDOW_KEY)
    if (stored && (WASTE_SPANS as readonly string[]).includes(stored)) return stored as WasteSpan
  } catch {
    // A blocked store is a page that opens on the default.
  }
  return '7d'
}

function rememberSpan(span: WasteSpan) {
  try {
    window.localStorage.setItem(WINDOW_KEY, span)
  } catch {
    // Remembering the window is a convenience; the choice still applies now.
  }
}

/** Dash is "not declared" or "not measured", never zero — the title says which. */
function Reading({
  value,
  format,
  missing,
}: {
  value: number | undefined
  format: (value: number) => string
  missing: string
}) {
  if (value === undefined) {
    return (
      <span className="text-faint" title={missing}>
        -
      </span>
    )
  }
  return <span className="font-data tabular-nums">{format(value)}</span>
}

function DimensionCells({
  dimension,
  format,
  container,
}: {
  dimension: WasteDimension
  format: (value: number) => string
  container: WasteContainer
}) {
  return (
    <>
      <Td className="text-body">
        <Reading value={dimension.request} format={format} missing="No request is declared" />
      </Td>
      <Td className="text-meta text-muted">
        <Reading
          value={dimension.observed}
          format={format}
          missing={container.note ?? 'Not measured'}
        />
      </Td>
      <Td className="text-body">
        {dimension.over ? (
          <span className="font-data font-semibold text-fg tabular-nums">
            {format(dimension.recommended ?? 0)}
          </span>
        ) : (
          <span className="text-faint" title="Unchanged">
            keep
          </span>
        )}
      </Td>
    </>
  )
}

export function WorkloadSheet({
  workload,
  onClose,
}: {
  workload: WasteWorkload
  onClose: () => void
}) {
  const patch = rightsizingPatch(workload)
  const notes = workload.containers.filter((container) => container.note)
  return (
    <Sheet
      title={workload.name}
      eyebrow={`${workload.kind} · ${workload.namespace}`}
      onClose={onClose}
      width="lg"
    >
      <div className="flex flex-col gap-5">
        {workload.rollout ? (
          <Notice tone="info">
            A rollout is in progress. The newest pod&rsquo;s request is shown.
          </Notice>
        ) : null}

        <div className="card min-w-0 overflow-hidden">
          <Table>
            <thead>
              <tr>
                <Th className="w-[22%]">Container</Th>
                <Th>CPU request</Th>
                <Th>p95 used</Th>
                <Th>Suggested</Th>
                <Th>Memory request</Th>
                <Th>Peak used</Th>
                <Th>Suggested</Th>
              </tr>
            </thead>
            <tbody>
              {workload.containers.map((container) => (
                <Row key={container.name}>
                  <Td className="truncate">
                    <span className="font-data text-body font-semibold text-fg">
                      {container.name}
                    </span>
                    {container.sidecar ? (
                      <span className="ml-1.5 text-meta text-faint">sidecar</span>
                    ) : null}
                  </Td>
                  <DimensionCells dimension={container.cpu} format={formatCPU} container={container} />
                  <DimensionCells
                    dimension={container.memory}
                    format={formatMemory}
                    container={container}
                  />
                </Row>
              ))}
            </tbody>
          </Table>
        </div>

        {notes.map((container) => (
          <p key={container.name} className="text-meta text-muted">
            <span className="font-data text-fg">{container.name}</span>: {container.note}
          </p>
        ))}

        {patch ? (
          <div className="flex flex-col gap-3">
            <CodeBlock label="Suggested change" value={patch} />
            <CodeBlock label="Apply it by hand" value={rightsizingCommand(workload)} />
            <p className="text-meta text-muted">
              Apply it where the manifest is kept, or the next sync undoes it.
            </p>
          </div>
        ) : null}
      </div>
    </Sheet>
  )
}

/**
 * WorkloadsSection is the one reading that needs history. Without a metrics
 * datasource it says so and points at where one is registered, rather than
 * showing an empty list that reads as a clean cluster.
 */
export function WorkloadsSection({
  report,
  busy,
  isAdmin,
  clusterId,
  onOpen,
}: {
  report: ClusterWaste | null
  busy: boolean
  isAdmin: boolean
  clusterId: number
  onOpen: (workload: WasteWorkload) => void
}) {
  const sized = report?.workloads_available ?? false
  const currency = report?.cost?.currency
  // Nothing found and nothing measured are different answers: a workload with
  // too little history is not one that asks for the right amount.
  const checked = report?.summary.workloads_checked ?? 0
  const notSized =
    (report?.summary.workloads_short_history ?? 0) + (report?.summary.workloads_unmeasured ?? 0)
  const unsized = checked > 0 && notSized >= checked
  return (
    <section className="card min-w-0 overflow-hidden" aria-labelledby="waste-workloads">
      <div className="border-b border-line-soft px-5 pt-4 pb-3.5">
        <h2 id="waste-workloads" className="text-heading text-fg">
          Over-requested workloads
        </h2>
      </div>

      {busy && !report ? <TableSkeleton columns={5} rows={4} label="Reading usage" /> : null}

      {report && !sized ? (
        <div className="p-5">
          <Notice tone="info">
            {report.workloads_reason}{' '}
            {isAdmin ? (
              <Link to={clusterPageHref(clusterId, 'integrations')} className="text-accent hover:underline">
                Connect metrics
              </Link>
            ) : null}
          </Notice>
        </div>
      ) : null}

      {report && sized && report.workloads.length === 0 ? (
        <p className="px-5 py-10 text-center text-body text-muted">
          {unsized ? 'Not enough history' : 'None'}
          {!unsized && notSized > 0 ? `. ${notSized} of ${checked} not sized yet` : ''}
        </p>
      ) : null}

      {report && sized && report.workloads.length > 0 ? (
        <>
          <Table>
            <thead>
              <tr>
                <Th className="w-[34%]">Workload</Th>
                <Th className="hidden md:table-cell">Namespace</Th>
                <Th className="w-[12%]">Pods</Th>
                <Th className="w-[16%]">CPU to give back</Th>
                <Th className="w-[16%]">Memory to give back</Th>
                {currency ? <Th className="w-[14%]">Per month</Th> : null}
              </tr>
            </thead>
            <tbody>
              {report.workloads.map((workload) => (
                <Row
                  key={`${workload.namespace}/${workload.kind}/${workload.name}`}
                  onOpen={() => onOpen(workload)}
                >
                  <Td className="truncate">
                    <button
                      type="button"
                      className="flex min-w-0 flex-col items-start gap-0.5 text-left"
                      onClick={() => onOpen(workload)}
                    >
                      <span className="truncate font-data text-body font-semibold text-fg transition-colors group-hover/row:text-accent">
                        {workload.name}
                      </span>
                      <span className="text-meta text-faint">
                        {workload.kind}
                        {workload.rollout ? ' · rolling out' : ''}
                      </span>
                    </button>
                  </Td>
                  <Td className="hidden truncate font-data text-meta text-muted md:table-cell">
                    {workload.namespace}
                  </Td>
                  <Td className="font-data text-meta text-muted tabular-nums">
                    {workload.replicas}
                  </Td>
                  <Td className="text-body">
                    {workload.reclaimable.cpu > 0 ? (
                      <span className="font-data tabular-nums">
                        {formatCPU(workload.reclaimable.cpu)}
                      </span>
                    ) : (
                      <span className="text-faint">-</span>
                    )}
                  </Td>
                  <Td className="text-body">
                    {workload.reclaimable.memory > 0 ? (
                      <span className="font-data tabular-nums">
                        {formatMemory(workload.reclaimable.memory)}
                      </span>
                    ) : (
                      <span className="text-faint">-</span>
                    )}
                  </Td>
                  {currency ? (
                    <Td className="text-body">
                      <Money amount={workload.monthly} currency={currency} />
                    </Td>
                  ) : null}
                </Row>
              ))}
            </tbody>
          </Table>
          {report.workloads_total > report.workloads.length ? (
            <p className="border-t border-line-soft px-5 py-3 text-meta text-muted">
              {report.workloads.length} of {report.workloads_total}, largest first
            </p>
          ) : null}
        </>
      ) : null}
    </section>
  )
}

/** Money is the server's figure or a dash: an unpriced row is never a zero. */
function Money({ amount, currency }: { amount: number | undefined; currency: string }) {
  if (amount === undefined) {
    return (
      <span className="text-faint" title="No rate for this">
        -
      </span>
    )
  }
  return <span className="font-data tabular-nums">{formatMoney(amount, currency)}</span>
}

export function ReservedSheet({
  namespace,
  currency,
  onClose,
}: {
  namespace: ReservedNamespace
  currency: string | undefined
  onClose: () => void
}) {
  return (
    <Sheet title={namespace.namespace} onClose={onClose} width="lg">
      <div className="flex flex-col gap-4">
        <p className="font-data text-body text-muted tabular-nums">
          {formatCPU(namespace.cpu)} · {formatMemory(namespace.memory)}
          {currency && namespace.monthly !== undefined
            ? ` · ${formatMoney(namespace.monthly, currency)} a month`
            : ''}
        </p>
        <div className="card min-w-0 overflow-hidden">
          <Table>
            <thead>
              <tr>
                <Th className="w-[40%]">Workload</Th>
                <Th>Pods</Th>
                <Th>CPU</Th>
                <Th>Memory</Th>
                {currency ? <Th>Per month</Th> : null}
              </tr>
            </thead>
            <tbody>
              {namespace.workloads.map((workload) => (
                <Row key={`${workload.kind}/${workload.name}`}>
                  <Td className="truncate">
                    <span className="flex min-w-0 flex-col gap-0.5">
                      <span className="truncate font-data text-body font-semibold text-fg">
                        {workload.name}
                      </span>
                      <span className="text-meta text-faint">{workload.kind}</span>
                    </span>
                  </Td>
                  <Td className="font-data text-meta text-muted tabular-nums">{workload.pods}</Td>
                  <Td className="font-data text-body tabular-nums">{formatCPU(workload.cpu)}</Td>
                  <Td className="font-data text-body tabular-nums">
                    {formatMemory(workload.memory)}
                  </Td>
                  {currency ? (
                    <Td className="text-body">
                      <Money amount={workload.monthly} currency={currency} />
                    </Td>
                  ) : null}
                </Row>
              ))}
            </tbody>
          </Table>
        </div>
        {namespace.workloads_total > namespace.workloads.length ? (
          <p className="text-meta text-muted">
            Showing the {namespace.workloads.length} that reserve the most of{' '}
            {namespace.workloads_total}; the namespace’s total counts them all.
          </p>
        ) : null}
      </div>
    </Sheet>
  )
}

/**
 * ReservedSection is what the cluster's placed pods reserve, by namespace —
 * the figure a node-billed cluster pays for. It needs no history and no
 * rates; with rates, each row is priced.
 */
export function ReservedSection({
  report,
  busy,
  onOpen,
}: {
  report: ClusterWaste | null
  busy: boolean
  onOpen: (namespace: ReservedNamespace) => void
}) {
  const reserved = report?.reserved
  const currency = report?.cost?.currency
  return (
    <section className="card min-w-0 overflow-hidden" aria-labelledby="cost-reserved">
      <div className="flex flex-wrap items-start justify-between gap-3 border-b border-line-soft px-5 pt-4 pb-3.5">
        <div className="min-w-0">
          <h2 id="cost-reserved" className="text-heading text-fg">
            Reserved
          </h2>
        </div>
        {reserved ? (
          <div className="flex flex-col items-end gap-0.5 text-right">
            {currency && reserved.monthly !== undefined ? (
              <span className="font-data text-title text-fg tabular-nums">
                {formatMoney(reserved.monthly, currency)}
                <span className="ml-1 text-meta font-normal text-muted">a month</span>
              </span>
            ) : null}
            <span className="font-data text-meta text-muted tabular-nums">
              {formatCPU(reserved.cpu)} · {formatMemory(reserved.memory)} · {reserved.pods}{' '}
              {reserved.pods === 1 ? 'pod' : 'pods'}
            </span>
          </div>
        ) : null}
      </div>

      {busy && !report ? <TableSkeleton columns={5} rows={4} label="Reading requests" /> : null}

      {report && !currency && report.cost_reason ? (
        <p className="border-b border-line-soft px-5 py-3 text-meta text-muted">{report.cost_reason}</p>
      ) : null}

      {reserved && reserved.namespaces.length === 0 ? (
        <p className="px-5 py-10 text-center text-body text-muted">
          Nothing reserved
        </p>
      ) : null}

      {reserved && reserved.namespaces.length > 0 ? (
        <Table>
          <thead>
            <tr>
              <Th className="w-[34%]">Namespace</Th>
              <Th>Pods</Th>
              <Th>CPU</Th>
              <Th>Memory</Th>
              {currency ? <Th>Per month</Th> : null}
            </tr>
          </thead>
          <tbody>
            {reserved.namespaces.map((namespace) => (
              <Row key={namespace.namespace} onOpen={() => onOpen(namespace)}>
                <Td className="truncate">
                  <button
                    type="button"
                    className="truncate text-left font-data text-body font-semibold text-fg transition-colors group-hover/row:text-accent"
                    onClick={() => onOpen(namespace)}
                  >
                    {namespace.namespace}
                  </button>
                </Td>
                <Td className="font-data text-meta text-muted tabular-nums">{namespace.pods}</Td>
                <Td className="font-data text-body tabular-nums">{formatCPU(namespace.cpu)}</Td>
                <Td className="font-data text-body tabular-nums">
                  {formatMemory(namespace.memory)}
                </Td>
                {currency ? (
                  <Td className="text-body">
                    <Money amount={namespace.monthly} currency={currency} />
                  </Td>
                ) : null}
              </Row>
            ))}
          </tbody>
        </Table>
      ) : null}

      {reserved && (reserved.namespaces_total > reserved.namespaces.length || reserved.unscheduled > 0) ? (
        <p className="border-t border-line-soft px-5 py-3 text-meta text-muted">
          {reserved.namespaces_total > reserved.namespaces.length
            ? `${reserved.namespaces.length} of ${reserved.namespaces_total} namespaces, largest first. `
            : ''}
          {reserved.unscheduled > 0
            ? `${reserved.unscheduled} ${reserved.unscheduled === 1 ? 'pod is' : 'pods are'} not placed yet.`
            : ''}
        </p>
      ) : null}
      {report?.cost ? (
        <div className="border-t border-line-soft px-5 py-4">
          <DetailList rows={rateLines(report.cost.rates)} columns={2} />
        </div>
      ) : null}
    </section>
  )
}

type WasteTab = 'reserved' | 'workloads' | 'storage' | 'balancers'

const WASTE_TABS: Array<{ value: WasteTab; label: string }> = [
  { value: 'reserved', label: 'Reserved' },
  { value: 'workloads', label: 'Workloads' },
  { value: 'storage', label: 'Storage' },
  { value: 'balancers', label: 'Load balancers' },
]

export function Waste() {
  const params = useParams<{ id: string }>()
  const { user } = useAuth()
  const { clusters, loading: clustersLoading } = useClusters()
  const clusterId = Number(params.id)
  const [span, setSpan] = useState<WasteSpan>(storedSpan)
  const [open, setOpen] = useState<WasteWorkload | null>(null)
  const [openNamespace, setOpenNamespace] = useState<ReservedNamespace | null>(null)
  const [ratesOpen, setRatesOpen] = useState(false)
  const [tabParam, setTab] = useUrlText('tab', 'reserved')
  const tab = WASTE_TABS.some((entry) => entry.value === tabParam) ? (tabParam as WasteTab) : 'reserved'

  const cluster =
    clusters.find(
      (entry) =>
        entry.id === clusterId && entry.connection_mode === 'agent' && entry.agent_attached,
    ) ?? null
  const unreachable = cluster ? null : (clusters.find((entry) => entry.id === clusterId) ?? null)

  const report = useCachedQuery(cluster ? queryKey('waste', cluster.id, span) : null, async () => {
    if (!cluster) throw new Error('no cluster is selected')
    return fetchClusterWaste(cluster.id, span)
  })

  if (!clustersLoading && !cluster) {
    return (
      <AppShell title="Cost & waste">
        <ClusterUnavailable cluster={unreachable} />
      </AppShell>
    )
  }

  const loaded = report.data
  const busy = report.loading || report.revalidating
  const summary = loaded?.summary
  const sized = loaded?.workloads_available ?? false
  const isAdmin = user?.role === 'admin'
  const currency = loaded?.cost?.currency
  const costSentence = loaded ? wasteCostSentence(loaded) : null

  return (
    <AppShell
      title="Cost & waste"
      docs={DOCS.pages.waste}
      fullWidth
      actions={
        <div className="flex flex-wrap items-center gap-2">
          <Segmented
            ariaLabel="Usage window"
            value={span}
            onChange={(next) => {
              setSpan(next)
              rememberSpan(next)
            }}
            options={WASTE_SPANS.map((value) => ({ value, label: value }))}
          />
          {isAdmin ? (
            <Button onClick={() => setRatesOpen(true)} disabled={!loaded}>
              <Coins aria-hidden="true" className="size-4" />
              {loaded?.cost ? 'Rates' : 'Set rates'}
            </Button>
          ) : null}
          <Button onClick={() => void report.refresh()} disabled={busy}>
            <RefreshCw aria-hidden="true" className={`size-4 ${busy ? 'animate-spin' : ''}`} />
            Refresh
          </Button>
        </div>
      }
    >
      <div className="flex min-w-0 flex-col gap-4">
        {report.error ? (
          <Notice tone="error">
            {errorMessage(report.error, 'Could not read what this cluster leaves unused.')}
          </Notice>
        ) : null}
        {loaded?.truncated || loaded?.usage_truncated ? (
          <Notice tone="warn">
            This list is partial. The cluster is larger than one read.
          </Notice>
        ) : null}

        {summary ? (
          <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-4">
            <StatTile
              icon={Cpu}
              label="CPU to give back"
              value={sized ? formatCPU(summary.reclaimable_cpu) : '-'}
              dim={!sized}
              sub={sized ? undefined : 'Not enough history'}
            />
            <StatTile
              icon={MemoryStick}
              label="Memory to give back"
              value={sized ? formatMemory(summary.reclaimable_memory) : '-'}
              dim={!sized}
              sub={sized ? undefined : 'Not enough history'}
            />
            <StatTile
              icon={HardDrive}
              label="Unused storage"
              value={formatMemory(summary.unused_storage)}
              sub={
                currency && summary.monthly?.unused_storage !== undefined
                  ? `${formatMoney(summary.monthly.unused_storage, currency)} a month`
                  : undefined
              }
            />
            <StatTile
              icon={Network}
              label="Idle load balancers"
              value={loaded?.load_balancers_available ? summary.idle_load_balancers : '-'}
              dim={!loaded?.load_balancers_available}
              tone={summary.idle_load_balancers > 0 ? 'warn' : 'neutral'}
              sub={
                currency && summary.monthly?.idle_load_balancers !== undefined
                  ? `${formatMoney(summary.monthly.idle_load_balancers, currency)} a month`
                  : undefined
              }
            />
          </div>
        ) : null}

        {costSentence ? <p className="px-1 text-body text-fg">{costSentence}</p> : null}

        <Tabs<WasteTab>
          ariaLabel="Cost and waste"
          value={tab}
          onChange={setTab}
          options={WASTE_TABS}
        />

        {tab === 'reserved' ? (
        <ReservedSection
          report={loaded ?? null}
          busy={busy}
          onOpen={setOpenNamespace}
        />
        ) : null}
        {tab === 'workloads' ? (
        <WorkloadsSection
          report={loaded ?? null}
          busy={busy}
          isAdmin={isAdmin}
          clusterId={clusterId}
          onOpen={setOpen}
        />
        ) : null}
        {tab === 'storage' ? (
        <section className="card min-w-0 overflow-hidden" aria-labelledby="waste-volumes">
          <div className="border-b border-line-soft px-5 pt-4 pb-3.5">
            <h2 id="waste-volumes" className="text-heading text-fg">
              Unused storage
            </h2>
          </div>
          {loaded && !loaded.volumes_pv_available && loaded.volumes_pv_reason ? (
            <div className="px-5 pt-4">
              <Notice tone="info">{loaded.volumes_pv_reason}</Notice>
            </div>
          ) : null}
          {loaded && loaded.volumes.length === 0 ? (
            <p className="px-5 py-10 text-center text-body text-muted">
              None
            </p>
          ) : null}
          {loaded && loaded.volumes.length > 0 ? (
            <Table>
              <thead>
                <tr>
                  <Th className="w-[26%]">Name</Th>
                  <Th className="w-[14%]">State</Th>
                  <Th className="w-[10%]">Size</Th>
                  <Th className="hidden lg:table-cell w-[14%]">Storage class</Th>
                  <Th>Reason</Th>
                  {currency && loaded.cost?.rates.storage_gib_month !== undefined ? (
                    <Th className="w-[11%]">Per month</Th>
                  ) : null}
                </tr>
              </thead>
              <tbody>
                {loaded.volumes.map((volume) => (
                  <Row key={`${volume.kind}/${volume.namespace ?? ''}/${volume.name}`}>
                    <Td className="truncate">
                      <span className="flex min-w-0 flex-col gap-0.5">
                        <span className="truncate font-data text-body font-semibold text-fg">
                          {volume.name}
                        </span>
                        <span className="truncate text-meta text-faint">
                          {volume.kind === 'PersistentVolume'
                            ? 'PersistentVolume'
                            : `PersistentVolumeClaim · ${volume.namespace}`}
                        </span>
                      </span>
                    </Td>
                    <Td>
                      <Pill tone={volume.state === 'unmounted' ? 'idle' : 'warn'}>
                        {VOLUME_STATE_LABEL[volume.state]}
                      </Pill>
                    </Td>
                    <Td className="font-data text-body tabular-nums">
                      {volume.capacity > 0 ? formatMemory(volume.capacity) : '-'}
                    </Td>
                    <Td className="hidden truncate font-data text-meta text-muted lg:table-cell">
                      {volume.storage_class || '-'}
                    </Td>
                    <Td className="text-meta text-muted">{volumeExplanation(volume)}</Td>
                    {currency && loaded.cost?.rates.storage_gib_month !== undefined ? (
                      <Td className="text-body">
                        <Money amount={volume.monthly} currency={currency} />
                      </Td>
                    ) : null}
                  </Row>
                ))}
              </tbody>
            </Table>
          ) : null}
        </section>
        ) : null}
        {tab === 'balancers' ? (
        <section className="card min-w-0 overflow-hidden" aria-labelledby="waste-balancers">
          <div className="border-b border-line-soft px-5 pt-4 pb-3.5">
            <h2 id="waste-balancers" className="text-heading text-fg">
              Idle load balancers
            </h2>
          </div>
          {loaded && !loaded.load_balancers_available && loaded.load_balancers_reason ? (
            <div className="p-5">
              <Notice tone="info">{loaded.load_balancers_reason}</Notice>
            </div>
          ) : null}
          {loaded && loaded.load_balancers_available && loaded.load_balancers.length === 0 ? (
            <p className="px-5 py-10 text-center text-body text-muted">
              None
            </p>
          ) : null}
          {loaded && loaded.load_balancers.length > 0 ? (
            <Table>
              <thead>
                <tr>
                  <Th className="w-[28%]">Service</Th>
                  <Th className="w-[18%]">State</Th>
                  <Th>Addresses</Th>
                  <Th className="w-[12%]">Age</Th>
                  {currency && loaded.cost?.rates.load_balancer_hour !== undefined ? (
                    <Th className="w-[12%]">Per month</Th>
                  ) : null}
                </tr>
              </thead>
              <tbody>
                {loaded.load_balancers.map((balancer) => (
                  <Row key={`${balancer.namespace}/${balancer.name}`}>
                    <Td className="truncate">
                      <span className="flex min-w-0 flex-col gap-0.5">
                        <span className="truncate font-data text-body font-semibold text-fg">
                          {balancer.name}
                        </span>
                        <span className="truncate font-data text-meta text-faint">
                          {balancer.namespace}
                        </span>
                      </span>
                    </Td>
                    <Td>
                      <Pill tone="warn">{BALANCER_STATE_LABEL[balancer.state]}</Pill>
                    </Td>
                    <Td className="truncate font-data text-meta text-muted">
                      {balancer.addresses.length > 0
                        ? balancer.addresses.join(', ')
                        : '-'}
                    </Td>
                    <Td className="text-meta text-muted">
                      <Age iso={balancer.created_at} />
                    </Td>
                    {currency && loaded.cost?.rates.load_balancer_hour !== undefined ? (
                      <Td className="text-body">
                        <Money amount={balancer.monthly} currency={currency} />
                      </Td>
                    ) : null}
                  </Row>
                ))}
              </tbody>
            </Table>
          ) : null}
        </section>
        ) : null}
      </div>

      {open && loaded ? (
        <WorkloadSheet workload={open} onClose={() => setOpen(null)} />
      ) : null}
      {openNamespace ? (
        <ReservedSheet
          namespace={openNamespace}
          currency={currency}
          onClose={() => setOpenNamespace(null)}
        />
      ) : null}
      {ratesOpen && cluster ? (
        <CostRatesSheet
          clusterId={cluster.id}
          clusterName={cluster.name}
          rates={loaded?.cost?.rates ?? null}
          onClose={() => setRatesOpen(false)}
          onSaved={() => void report.refresh()}
        />
      ) : null}
    </AppShell>
  )
}
