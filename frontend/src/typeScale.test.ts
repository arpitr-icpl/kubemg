import { describe, expect, it } from 'vitest'

/*
 * Type is seven roles (`@theme` in index.css): meta, body, heading, title,
 * figure, display and code. The console had drifted to twenty-one sizes half a
 * pixel apart, one reasonable-looking change at a time, so the rule is held
 * here rather than remembered.
 */

const sources = import.meta.glob('./**/*.{ts,tsx}', {
  query: '?raw',
  import: 'default',
  eager: true,
}) as Record<string, string>

/** The wordmark is a drawing set in type: its size is its own. */
const WORDMARK = /<(?:Lockup|Wordmark)\b|font-brand/

function offences(pattern: RegExp, except?: RegExp): string[] {
  return Object.entries(sources)
    .filter(([file]) => !file.includes('.test.'))
    .flatMap(([file, source]) =>
      source
        .split('\n')
        .map((line, index) => ({ line, at: `${file}:${index + 1}` }))
        .filter(({ line }) => pattern.test(line) && !WORDMARK.test(line) && !except?.test(line))
        .map(({ at, line }) => `${at} ${line.trim().slice(0, 100)}`),
    )
}

describe('the type scale', () => {
  it('has no size outside the seven roles', () => {
    expect(offences(/\btext-\[[\d.]+(?:px|rem|em)\]/)).toEqual([])
    expect(offences(/["'`\s:]text-(?:xs|sm|base|lg|xl|\dxl)\b/)).toEqual([])
  })

  it('uses 400, 500 and 600 only', () => {
    expect(offences(/\bfont-(?:bold|extrabold|black|light|thin)\b/)).toEqual([])
  })

  it('leaves line height to the role', () => {
    // The manifest view pairs its gutter with the text line for line.
    expect(offences(/\bleading-(?:relaxed|snug|loose|\d|\[)/, /const TYPE = /)).toEqual([])
  })

  it('still reads the sources', () => {
    expect(offences(/\btext-body\b/).length).toBeGreaterThan(100)
  })
})
