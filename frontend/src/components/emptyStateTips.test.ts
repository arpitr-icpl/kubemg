import { describe, expect, it } from 'vitest'

/*
 * An EmptyState's children go into a tooltip unless it says detail="visible",
 * and a tooltip is hidden and takes no pointer: a button or link put there can
 * be neither seen nor clicked nor reached by keyboard. Anything interactive
 * belongs in `action`. Held here because nothing at the call site looks wrong.
 * A child component that draws a button is past what a source scan can see;
 * InfoTip itself reports that one in the console during development.
 */

const sources = import.meta.glob('../**/*.tsx', { query: '?raw', import: 'default', eager: true }) as Record<
  string,
  string
>

const INTERACTIVE = /<(?:Button|button|a|Link|NavLink|DocsLink|CopyButton|input|select|textarea)\b|\bonClick=/

type Use = { file: string; title: string; detail: string | null; children: string }

/** The end of a JSX opening tag that starts at `from`, skipping a `>` inside
    `{…}` or inside a quoted attribute value. */
function tagEnd(source: string, from: number): number {
  let depth = 0
  let quote: string | null = null
  for (let i = from; i < source.length; i++) {
    const c = source[i]
    if (quote) {
      if (c === quote) quote = null
    } else if (depth === 0 && (c === '"' || c === "'")) quote = c
    else if (c === '{') depth++
    else if (c === '}') depth--
    else if (c === '>' && depth === 0) return i
  }
  return -1
}

/** Every `<EmptyState>` with children, by file. */
function uses(): Use[] {
  const out: Use[] = []
  for (const [file, source] of Object.entries(sources)) {
    if (file.includes('.test.')) continue
    for (const match of source.matchAll(/<EmptyState\b/g)) {
      const start = match.index ?? 0
      const end = tagEnd(source, start)
      if (end === -1 || source[end - 1] === '/') continue
      const tag = source.slice(start, end)
      const close = source.indexOf('</EmptyState>', end)
      out.push({
        file,
        title: /\btitle=(?:"([^"]*)"|\{([^}]*)\})/.exec(tag)?.slice(1).find(Boolean) ?? '?',
        // `detail="visible"` or `detail={'visible'}`. Anything else is read as
        // the tooltip default, which is the side that fails safe.
        detail: /\bdetail=(?:"([^"]*)"|\{\s*['"]([^'"]*)['"]\s*\})/.exec(tag)?.slice(1).find(Boolean) ?? null,
        children: source.slice(end + 1, close),
      })
    }
  }
  return out
}

describe('EmptyState callers', () => {
  it('keep anything interactive out of the tooltip', () => {
    const hidden = uses()
      .filter((u) => u.detail !== 'visible' && INTERACTIVE.test(u.children))
      .map((u) => `${u.file}: ${u.title}`)
    expect(hidden).toEqual([])
  })

  it('are still found by this test', () => {
    // The guard above passes trivially if the pattern stopped matching.
    expect(uses().length).toBeGreaterThan(20)
  })
})
