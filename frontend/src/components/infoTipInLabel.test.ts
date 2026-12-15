import { describe, expect, it } from 'vitest'

/*
 * An InfoTip inside a <label> becomes part of the labelled control's name: a
 * checkbox reads as "Keep the diff About manifest diffs An update row…". The ⓘ
 * goes beside the label instead. Held here because the page looks the same
 * either way.
 */

const sources = import.meta.glob('../**/*.tsx', { query: '?raw', import: 'default', eager: true }) as Record<
  string,
  string
>

/** Every <label>…</label> that holds an InfoTip, by file and line. */
function tipsInLabels(): string[] {
  const out: string[] = []
  for (const [file, source] of Object.entries(sources)) {
    if (file.includes('.test.')) continue
    for (const match of source.matchAll(/<label\b/g)) {
      const start = match.index ?? 0
      const end = source.indexOf('</label>', start)
      if (end === -1) continue
      if (source.slice(start, end).includes('<InfoTip')) {
        out.push(`${file}:${source.slice(0, start).split('\n').length}`)
      }
    }
  }
  return out
}

describe('InfoTip', () => {
  it('is never inside a label', () => {
    expect(tipsInLabels()).toEqual([])
  })

  it('is still found by this test', () => {
    // The guard above passes trivially if no file used either.
    const files = Object.values(sources).filter((s) => s.includes('<InfoTip') && s.includes('<label'))
    expect(files.length).toBeGreaterThan(0)
  })
})
