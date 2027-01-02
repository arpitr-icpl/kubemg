import { useCallback, useEffect, useRef, useState } from 'react'
import { withFreshReads } from '../api/client'
import type { Cluster } from '../api/types'
import { fanOut } from './fanOut'

export interface FleetRead<Answer> {
  /** By cluster id. A cluster with no entry has not answered yet. */
  answers: Record<number, PromiseSettledResult<Answer>>
  reading: boolean
  /** Asks every cluster again, past the server's short cache. */
  refresh: () => void
}

/**
 * Asks every cluster one question when the page opens, a few at a time. It does
 * not repeat by itself: the cost is one read per cluster, so a person asks for it.
 *
 * A cluster that joins while the page is open is asked; the others are not asked
 * again. A different `question` (a changed filter) throws the old answers away. A
 * refresh keeps each answer on screen until its cluster has given the next one.
 */
export function useFleetRead<Answer>(
  clusters: readonly Cluster[],
  read: (clusterId: number) => Promise<Answer>,
  question = '',
): FleetRead<Answer> {
  const [answers, setAnswers] = useState<FleetRead<Answer>['answers']>({})
  const [open, setOpen] = useState(true)
  const [round, setRound] = useState(0)
  const asked = useRef({ question, round, answered: new Set<number>() })
  const latest = useRef(read)
  useEffect(() => {
    latest.current = read
  })

  const key = clusters.map((cluster) => cluster.id).join(',')
  useEffect(() => {
    const ids = key === '' ? [] : key.split(',').map(Number)
    const changed = asked.current.question !== question
    if (changed || asked.current.round !== round) {
      asked.current = { question, round, answered: new Set() }
    }
    const { answered } = asked.current
    for (const id of answered) if (!ids.includes(id)) answered.delete(id)
    setAnswers((current) =>
      changed
        ? {}
        : Object.fromEntries(ids.filter((id) => id in current).map((id) => [id, current[id]])),
    )

    const controller = new AbortController()
    setOpen(true)
    void fanOut(
      ids.filter((id) => !answered.has(id)),
      (id) => (round > 0 ? withFreshReads(() => latest.current(id)) : latest.current(id)),
      (id, result) => {
        answered.add(id)
        setAnswers((current) => ({ ...current, [id]: result }))
      },
      controller.signal,
    ).then(() => {
      if (!controller.signal.aborted) setOpen(false)
    })
    return () => controller.abort()
  }, [key, question, round])

  return { answers, reading: open, refresh: useCallback(() => setRound((n) => n + 1), []) }
}
