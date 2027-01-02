import type {
  Application,
  ApplicationAccess,
  ApplicationLevel,
  ApplicationPod,
  ApplicationTargetInput,
  Environment,
  MyApplicationCluster,
  User,
} from '../api/types'
import type { PodHealth, Tone } from './status'

/*
 * Applications: what somebody holds of them, and how one reads. The server
 * decides every call; this chooses what is worth drawing.
 */

export const LEVEL_LABEL: Record<ApplicationLevel, string> = {
  logs: 'Logs only',
  viewer: 'Viewer',
}

/**
 * Whether applications are all this person can reach, which is what moves their
 * home page and shortens their menu. Unless the server has said so, no: guessing
 * would take the fleet away from somebody who has it.
 */
export function onlyApplications(user: User | null): boolean {
  return (
    user !== null &&
    user.role !== 'admin' &&
    user.application_access === true &&
    user.cluster_access === false
  )
}

/** Where the level starts in the form: the narrower one in production. */
export function startingLevel(environment: Environment | undefined): ApplicationLevel {
  return environment === 'dev' || environment === 'staging' ? 'viewer' : 'logs'
}

/** One target as a string, for comparing two. The parts cannot hold a space. */
export function targetKey(target: ApplicationTargetInput): string {
  return [target.cluster_id, target.namespace, target.kind, target.value].join(' ')
}

/** An object as a target's value names it. The core API group is written as none. */
export function objectValue(object: { kind: string; group: string; name: string }): string {
  return `${object.group ? `${object.kind}.${object.group}` : object.kind}/${object.name}`
}

/** A target in words: its name, and what kind of thing it is. */
export function describeTarget({ kind, value }: Pick<ApplicationTargetInput, 'kind' | 'value'>): {
  name: string
  type: string
} {
  if (kind === 'helm_release') return { name: value, type: 'Helm release' }
  if (kind === 'label') return { name: value, type: 'Label' }
  const slash = value.indexOf('/')
  const address = value.slice(0, slash)
  const dot = address.indexOf('.')
  return {
    name: value.slice(slash + 1),
    // Two groups can serve one kind, so the group stays in sight.
    type: dot < 0 ? address : `${address.slice(0, dot)} (${address.slice(dot + 1)})`,
  }
}

/** The clusters an application runs on, each once: where access can be given. */
export function applicationClusters(
  application: Application,
): Array<{ id: number; name: string; environment: Environment }> {
  const found = new Map<number, { id: number; name: string; environment: Environment }>()
  for (const target of application.targets) {
    found.set(target.cluster_id, {
      id: target.cluster_id,
      name: target.cluster_name,
      environment: target.environment,
    })
  }
  return [...found.values()]
}

/** Who holds a grant, and which of the two kinds of holder it is. */
export function accessHolder(access: ApplicationAccess): { name: string; group: boolean } {
  if (access.group) return { name: access.group.name, group: true }
  return { name: access.user?.username ?? 'Unknown', group: false }
}

/** How many of a pod's containers are ready. An init container is not one of them. */
export function containersReady(pod: ApplicationPod): { ready: number; total: number } {
  const running = pod.containers.filter((container) => !container.init)
  return { ready: running.filter((container) => container.ready).length, total: running.length }
}

/**
 * A pod as the state helpers read one. Whether it is ready is the pod's own
 * condition: every container can be ready while a readiness gate is not.
 */
export function podHealth(pod: ApplicationPod): PodHealth {
  return {
    phase: pod.phase,
    ready: pod.ready ? 1 : 0,
    total: 1,
    containers: pod.containers.map((container) => ({
      state: container.reason || container.state,
    })),
  }
}

/** One card's pod health. What could not be read is said, never counted as none. */
export function clusterHealth(cluster: MyApplicationCluster): { tone: Tone; text: string } {
  if (!cluster.connected) return { tone: 'bad', text: 'Cluster disconnected' }
  if (!cluster.pods) return { tone: 'warn', text: 'Pod health unknown' }
  const { ready, total } = cluster.pods
  if (total === 0) return { tone: 'idle', text: 'No pods' }
  return {
    tone: ready === total ? 'ok' : ready === 0 ? 'bad' : 'warn',
    text: `${ready} of ${total} pods ready`,
  }
}
