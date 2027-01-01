import { useMemo, useState } from 'react'
import { History } from 'lucide-react'
import { openMyApplicationLog } from '../../api/client'
import type { ApplicationPod, ApplicationRef, MyApplicationCluster } from '../../api/types'
import { podHealth } from '../../lib/applications'
import { podStateWord, podTone } from '../../lib/status'
import { LogView } from '../LogView'
import type { LogSource } from '../LogView'
import { Chip, Field, Pill, Select, Sheet } from '../primitives'

/** What the server sends when it is not told how many lines. */
const TAIL = 500

/** One pod's log, read through the application it belongs to. */
export function ApplicationLogSheet({
  application,
  cluster,
  pod,
  onClose,
}: {
  application: ApplicationRef
  cluster: MyApplicationCluster
  pod: ApplicationPod
  onClose: () => void
}) {
  const [container, setContainer] = useState(
    () => (pod.containers.find((entry) => !entry.init) ?? pod.containers[0])?.name ?? '',
  )
  const [previous, setPrevious] = useState(false)
  const restarted = (pod.containers.find((entry) => entry.name === container)?.restarts ?? 0) > 0
  const health = podHealth(pod)
  const { name, namespace } = pod

  const source = useMemo<LogSource>(() => {
    const log = {
      applicationId: application.id,
      clusterId: cluster.cluster_id,
      namespace,
      pod: name,
      container,
      tail: TAIL,
      previous,
    }
    return {
      tail: TAIL,
      read: async () => (await openMyApplicationLog(log)).text(),
      // A run that has ended writes nothing more.
      follow: previous
        ? undefined
        : (signal) => openMyApplicationLog({ ...log, follow: true }, signal),
    }
  }, [application.id, cluster.cluster_id, namespace, name, container, previous])

  return (
    <Sheet
      beside
      width="xl"
      title={name}
      eyebrow={`${application.name} · ${cluster.cluster_name} · ${namespace}`}
      status={<Pill tone={podTone(health)}>{podStateWord(health)}</Pill>}
      onClose={onClose}
    >
      <div className="flex flex-wrap items-end gap-3">
        {pod.containers.length > 1 ? (
          <div className="min-w-48 flex-1 sm:max-w-xs">
            <Field label="Container" htmlFor="application-log-container">
              <Select
                id="application-log-container"
                value={container}
                onChange={(event) => {
                  setContainer(event.target.value)
                  setPrevious(false)
                }}
              >
                {pod.containers.map((entry) => (
                  <option key={entry.name} value={entry.name}>
                    {entry.init ? `${entry.name} (init)` : entry.name}
                  </option>
                ))}
              </Select>
            </Field>
          </div>
        ) : null}
        {restarted || previous ? (
          <Chip
            active={previous}
            onClick={() => setPrevious((current) => !current)}
            title="The log from before the last restart"
          >
            <History aria-hidden="true" className="size-3.5" />
            Previous run
          </Chip>
        ) : null}
      </div>
      <LogView source={source} />
    </Sheet>
  )
}
