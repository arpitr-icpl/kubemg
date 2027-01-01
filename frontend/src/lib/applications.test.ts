import { describe, expect, it } from 'vitest'

import type { ApplicationPod, MyApplicationCluster, User } from '../api/types'
import {
  clusterHealth,
  containersReady,
  describeTarget,
  objectValue,
  onlyApplications,
  podHealth,
  startingLevel,
} from './applications'
import { podStateWord, podTone } from './status'

const user = (fields: object) => ({ id: 1, role: 'user', ...fields }) as unknown as User

describe('onlyApplications', () => {
  it('needs the server to have said both halves', () => {
    expect(onlyApplications(user({ application_access: true, cluster_access: false }))).toBe(true)
    expect(onlyApplications(user({ application_access: true, cluster_access: true }))).toBe(false)
    expect(onlyApplications(user({ application_access: false, cluster_access: false }))).toBe(false)
    expect(onlyApplications(user({ application_access: true }))).toBe(false)
    expect(onlyApplications(user({}))).toBe(false)
    expect(onlyApplications(null)).toBe(false)
  })

  it('never takes the fleet from an administrator', () => {
    const admin = user({ role: 'admin', application_access: true, cluster_access: false })
    expect(onlyApplications(admin)).toBe(false)
  })
})

it('starts on the narrower level in production and where the environment is not known', () => {
  expect(startingLevel('prod')).toBe('logs')
  expect(startingLevel(undefined)).toBe('logs')
  expect(startingLevel('staging')).toBe('viewer')
  expect(startingLevel('dev')).toBe('viewer')
})

describe('clusterHealth', () => {
  const at = (fields: object) =>
    clusterHealth({ connected: true, pods: null, ...fields } as unknown as MyApplicationCluster).text

  it('never reads what is unknown as none', () => {
    expect(at({})).toBe('Pod health unknown')
    expect(at({ connected: false, pods: { ready: 0, total: 0 } })).toBe('Cluster disconnected')
    expect(at({ pods: { ready: 0, total: 0 } })).toBe('No pods')
    expect(at({ pods: { ready: 1, total: 3 } })).toBe('1 of 3 pods ready')
  })
})

describe('podHealth', () => {
  const pod = (containers: object[], ready = true) =>
    ({ phase: 'Running', ready, containers }) as unknown as ApplicationPod
  const container = (fields: object) => ({
    name: 'app', ready: true, restarts: 0, state: 'running', reason: '', init: false, ...fields,
  })

  it('leaves a finished init container out of the ready count', () => {
    const given = pod([
      container({ name: 'wait', init: true, ready: false, state: 'terminated', reason: 'Completed' }),
      container({}),
    ])
    expect(containersReady(given)).toEqual({ ready: 1, total: 1 })
    expect(podStateWord(podHealth(given))).toBe('Running')
    expect(podTone(podHealth(given))).toBe('ok')
  })

  it('takes the word of the pod over its containers', () => {
    const health = podHealth(pod([container({})], false))
    expect(podStateWord(health)).toBe('Not ready')
    expect(podTone(health)).toBe('warn')
  })

  it('names what a container is failing with', () => {
    const health = podHealth(
      pod([container({ ready: false, state: 'waiting', reason: 'CrashLoopBackOff' })], false),
    )
    expect(podStateWord(health)).toBe('CrashLoopBackOff')
    expect(podTone(health)).toBe('bad')
  })
})

it('writes an object the way the server reads one, with and without an API group', () => {
  expect(objectValue({ kind: 'StatefulSet', group: 'apps', name: 'cache' })).toBe('StatefulSet.apps/cache')
  expect(objectValue({ kind: 'Pod', group: '', name: 'debug' })).toBe('Pod/debug')
})

it('says what a target is in words', () => {
  const object = (value: string) => describeTarget({ kind: 'object', value })
  expect(object('Kafka.kafka.strimzi.io/events')).toEqual({ name: 'events', type: 'Kafka (kafka.strimzi.io)' })
  // A name can carry a dot and a colon of its own.
  expect(object('Pod/a.b:c')).toEqual({ name: 'a.b:c', type: 'Pod' })
  expect(describeTarget({ kind: 'helm_release', value: 'shop' })).toEqual({ name: 'shop', type: 'Helm release' })
})
