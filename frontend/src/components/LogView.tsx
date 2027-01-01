import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { ArrowDownToLine, Pause, Play, RefreshCw, WrapText } from 'lucide-react'
import { errorMessage } from '../api/client'
import { Button, Chip, Notice, SearchInput } from './primitives'

/** Where a log comes from. Memoise it: a new one is a new log to read. */
export interface LogSource {
  /** How many lines `read` asks for. */
  tail: number
  read: () => Promise<string>
  /** Absent where there is nothing to follow, such as a container that ended.
      Rejects with the reason when the stream is refused. */
  follow?: (signal: AbortSignal) => Promise<Response>
}

/** A chatty container would otherwise grow the buffer until the tab dies. */
const MAX_BUFFER = 400_000

/**
 * LogView shows the tail of one log, and can follow it live over a streamed
 * response. Aborting that is what closes the stream, which the bastion records
 * as a clean end.
 */
export function LogView({ source }: { source: LogSource }) {
  const [lines, setLines] = useState('')
  const [following, setFollowing] = useState(false)
  const [loading, setLoading] = useState(true)
  const [error, setError] = useState<string | null>(null)
  const [ended, setEnded] = useState(false)
  const [filter, setFilter] = useState('')
  const [wrap, setWrap] = useState(true)
  const [autoScroll, setAutoScroll] = useState(true)
  const bottom = useRef<HTMLDivElement | null>(null)
  // The source whose stream is what is on screen. Reading its tail when it stops
  // would replace the lines, and the reason it stopped, with something else.
  const streamed = useRef<LogSource | null>(null)
  const { follow } = source
  const streaming = following && follow !== undefined

  const load = useCallback(
    async (signal?: AbortSignal) => {
      setLoading(true)
      setEnded(false)
      try {
        const text = await source.read()
        if (signal?.aborted) return
        setLines(text)
        setError(null)
      } catch (err) {
        if (signal?.aborted) return
        setError(errorMessage(err, 'Could not read the log.'))
      }
      setLoading(false)
    },
    [source],
  )

  useEffect(() => {
    if (streaming || streamed.current === source) return
    const controller = new AbortController()
    setLines('')
    void load(controller.signal)
    return () => controller.abort()
  }, [load, source, streaming])

  useEffect(() => {
    if (!streaming || !follow) return
    const controller = new AbortController()
    streamed.current = source

    async function run(open: NonNullable<LogSource['follow']>) {
      setError(null)
      setEnded(false)
      try {
        const response = await open(controller.signal)
        if (controller.signal.aborted) return
        setLines('')
        const reader = response.body?.getReader()
        const decoder = new TextDecoder()
        while (reader) {
          const { done, value } = await reader.read()
          if (done) break
          const chunk = decoder.decode(value, { stream: true })
          setLines((current) => (current + chunk).slice(-MAX_BUFFER))
        }
        if (controller.signal.aborted) return
        setEnded(true)
      } catch (err) {
        if (controller.signal.aborted) return
        setError(errorMessage(err, 'The log stream stopped.'))
      }
      setLoading(false)
      setFollowing(false)
    }

    void run(follow)
    return () => {
      controller.abort()
      setLoading(false)
    }
  }, [streaming, follow, source])

  // Filtering is a view over the buffer, never a filter on the stream: the
  // whole point of narrowing a live log is being able to widen it again without
  // having lost the lines you were not looking at.
  const { shown, total, matched } = useMemo(() => {
    const all = lines.length > 0 ? lines.split('\n') : []
    const needle = filter.trim().toLowerCase()
    if (needle === '') return { shown: lines, total: all.length, matched: all.length }

    const hits = all.filter((line) => line.toLowerCase().includes(needle))
    return { shown: hits.join('\n'), total: all.length, matched: hits.length }
  }, [lines, filter])

  // The newest line is what somebody opens a log for, followed or not.
  useEffect(() => {
    if (autoScroll) bottom.current?.scrollIntoView?.({ block: 'nearest' })
  }, [shown, autoScroll])

  const empty =
    filter.trim() !== ''
      ? 'No line matches that.'
      : streaming
        ? 'Waiting for lines…'
        : loading
          ? 'Reading…'
          : error
            ? 'Nothing to show.'
            : 'No output.'

  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2.5">
      <div className="flex flex-wrap items-center gap-2">
        {follow ? (
          <Button type="button" size="sm" onClick={() => setFollowing(!streaming)}>
            {streaming ? (
              <Pause aria-hidden="true" className="size-3.5" />
            ) : (
              <Play aria-hidden="true" className="size-3.5" />
            )}
            {streaming ? 'Stop following' : 'Follow'}
          </Button>
        ) : null}
        {!streaming ? (
          <Button type="button" size="sm" onClick={() => void load()} disabled={loading}>
            <RefreshCw aria-hidden="true" className={`size-3.5 ${loading ? 'animate-spin' : ''}`} />
            Reload
          </Button>
        ) : null}

        <SearchInput
          className="min-w-40 flex-1"
          value={filter}
          onChange={setFilter}
          placeholder="Filter lines…"
          label="Filter log lines"
        />

        {/* Both toggles are chips rather than icon buttons: they are states, and
            a state has to read as a word and not only as a highlight. */}
        <Chip active={wrap} onClick={() => setWrap((current) => !current)}>
          <WrapText aria-hidden="true" className="size-3.5" />
          Wrap
        </Chip>
        <Chip active={autoScroll} onClick={() => setAutoScroll((current) => !current)}>
          <ArrowDownToLine aria-hidden="true" className="size-3.5" />
          Tail
        </Chip>
      </div>

      <div className="flex items-center gap-2 text-meta text-muted">
        {streaming ? (
          <span className="flex items-center gap-2">
            <span aria-hidden="true" className="breathe size-1.5 rounded-full bg-ok" />
            streaming
          </span>
        ) : ended ? (
          <span role="status">The stream ended. Reload to read again.</span>
        ) : (
          <span>last {source.tail} lines</span>
        )}
        <span className="ml-auto font-data text-meta text-faint tabular-nums">
          {filter.trim() !== '' ? `${matched} of ${total} lines` : `${total} lines`}
        </span>
      </div>

      {error ? <Notice tone="error">{error}</Notice> : null}

      <pre
        tabIndex={0}
        aria-label="Log lines"
        className={`max-h-[420px] min-h-[240px] flex-1 overflow-auto rounded-card border border-line bg-sunken px-3 py-2.5 font-mono text-code text-fg ${
          wrap ? 'whitespace-pre-wrap [overflow-wrap:anywhere]' : 'whitespace-pre'
        }`}
      >
        {shown || empty}
        <div ref={bottom} />
      </pre>
    </div>
  )
}
