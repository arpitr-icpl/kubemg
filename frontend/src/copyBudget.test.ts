import ts from 'typescript'
import { describe, expect, it } from 'vitest'

import { ALLOWED } from './copyBudget.allow'

/*
 * The console is quiet by default: a title is not explained under itself, a
 * hint does not repeat its label, and a paragraph belongs in the manual. Copy
 * grows one reasonable clause at a time, so the budget is held here.
 *
 * Words are counted on the syntax tree, not with a pattern: a conditional costs
 * its longer branch, and a value interpolated into a sentence costs one word.
 *
 * What has to be said in full (a refusal with its way out, something that
 * cannot be undone, a one-time secret, a security warning) has twenty words.
 * The few that need more are named in `copyBudget.allow.ts` with the reason.
 */

const sources = import.meta.glob('./**/*.{ts,tsx}', {
  query: '?raw',
  import: 'default',
  eager: true,
}) as Record<string, string>

/** Literal words allowed in each slot. */
const BUDGET = {
  description: 3,
  hint: 10,
  info: 25,
  tip: 25,
  paragraph: 20,
  notice: 20,
  empty: 12,
  /** Under a tile's figure: what the figure is of, never what the label means. */
  sub: 4,
  /** A sentence directly under a section's title. The title says it. */
  caption: 0,
  string: 25,
} as const
type Slot = keyof typeof BUDGET

const BANNED = [
  'rather than',
  'under your own identity',
  'the answer you want',
  'the console ',
  'audit trail keeps',
]

/** Drawn inside a sentence but read on their own: a control, a link, a tip. */
const APART = new Set(['InfoTip', 'DocsLink', 'Button', 'LinkButton', 'Link', 'button', 'a', 'code', 'Code'])

const words = (text: string) => text.split(/\s+/).filter((word) => /[\p{L}\p{N}]/u.test(word)).length

function cost(node: ts.Node | undefined): number {
  if (!node) return 0
  if (ts.isJsxText(node) || ts.isStringLiteralLike(node)) return words(node.text)
  if (ts.isTemplateExpression(node))
    return words(node.head.text) + node.templateSpans.reduce((sum, span) => sum + 1 + words(span.literal.text), 0)
  if (ts.isConditionalExpression(node)) return Math.max(cost(node.whenTrue), cost(node.whenFalse))
  if (ts.isParenthesizedExpression(node)) return cost(node.expression)
  if (ts.isBinaryExpression(node))
    return node.operatorToken.kind === ts.SyntaxKind.PlusToken
      ? cost(node.left) + cost(node.right)
      : cost(node.right)
  if (ts.isJsxExpression(node)) return cost(node.expression)
  if (ts.isJsxFragment(node)) return node.children.reduce((sum, child) => sum + cost(child), 0)
  if (ts.isJsxElement(node))
    return APART.has(node.openingElement.tagName.getText())
      ? 0
      : node.children.reduce((sum, child) => sum + cost(child), 0)
  return 0
}

/** The words written into a paragraph, leaving out the values it is there to show. */
function literal(node: ts.JsxElement): number {
  return node.children.reduce((sum, child) => sum + (ts.isJsxText(child) ? words(child.text) : 0), 0)
}

/** The paragraph directly under a heading, if there is one. */
function captionOf(heading: ts.JsxElement): ts.JsxElement | undefined {
  const parent = heading.parent
  if (!ts.isJsxElement(parent)) return undefined
  const after = parent.children
    .slice(parent.children.indexOf(heading) + 1)
    .find((child) => !(ts.isJsxText(child) && child.text.trim() === ''))
  return after && ts.isJsxElement(after) && after.openingElement.tagName.getText() === 'p' ? after : undefined
}

interface Over {
  at: string
  slot: Slot | 'banned'
  words: number
  text: string
}

function scan(): { over: Over[]; seen: Record<string, number> } {
  const over: Over[] = []
  const seen: Record<string, number> = {}
  for (const [path, source] of Object.entries(sources)) {
    if (/\.test\.|copyBudget|api\/types/.test(path)) continue
    const file = ts.createSourceFile(
      path,
      source,
      ts.ScriptTarget.Latest,
      true,
      path.endsWith('x') ? ts.ScriptKind.TSX : ts.ScriptKind.TS,
    )
    const check = (slot: Slot, node: ts.Node | undefined, price = cost(node)) => {
      if (!node || price === 0) return
      seen[slot] = (seen[slot] ?? 0) + 1
      const text = node.getText().replace(/\s+/g, ' ')
      if (price <= BUDGET[slot]) return
      if (ALLOWED.some((entry) => path.endsWith(entry.file) && text.includes(entry.text))) return
      over.push({
        at: `${path}:${file.getLineAndCharacterOfPosition(node.getStart()).line + 1}`,
        slot,
        words: price,
        text: text.slice(0, 120),
      })
    }
    const visit = (node: ts.Node) => {
      if (ts.isJsxAttribute(node)) {
        const name = node.name.getText()
        if (name === 'description' || name === 'hint' || name === 'info' || name === 'tip' || name === 'sub')
          check(name, node.initializer)
      }
      if (ts.isJsxElement(node)) {
        const tag = node.openingElement.tagName.getText()
        const slot = ({ p: 'paragraph', Notice: 'notice', EmptyState: 'empty', InfoTip: 'tip' } as const)[
          tag as 'p'
        ]
        if (slot) check(slot, node, node.children.reduce((sum, child) => sum + cost(child), 0))
        if (tag === 'h2' || tag === 'h3') {
          const under = captionOf(node)
          if (under) check('caption', under, literal(under))
        }
      }
      if (ts.isStringLiteralLike(node) || ts.isTemplateExpression(node)) {
        const name = ts.isJsxAttribute(node.parent) ? node.parent.name.getText() : ''
        const text = node.getText()
        // A path is geometry, and an error thrown at a developer is not the console's copy.
        const aside = name === 'd' || /^['"`]M-?\d/.test(text) || ts.isNewExpression(node.parent)
        if (!aside && name !== 'className' && !/[\n{;<]\s*$|:\s*\n|^`(?:apiVersion|#)/.test(text)) check('string', node)
        const banned = BANNED.find((phrase) => text.includes(phrase))
        if (banned) over.push({ at: path, slot: 'banned', words: 0, text: banned })
      }
      if (ts.isJsxText(node)) {
        const banned = BANNED.find((phrase) => node.text.replace(/\s+/g, ' ').includes(phrase))
        if (banned) over.push({ at: path, slot: 'banned', words: 0, text: banned })
      }
      ts.forEachChild(node, visit)
    }
    visit(file)
  }
  return { over, seen }
}

const { over, seen } = scan()

describe('the copy budget', () => {
  it('has nothing over it', () => {
    expect(over.map((o) => `${o.at} ${o.slot} ${o.words}w ${o.text}`)).toEqual([])
  })

  it('still reads the sources', () => {
    for (const slot of ['hint', 'paragraph', 'notice', 'string'] as const)
      expect(seen[slot] ?? 0, slot).toBeGreaterThan(40)
  })

  it('allows nothing that is no longer there', () => {
    const stale = ALLOWED.filter(
      (entry) =>
        !Object.entries(sources).some(
          ([path, source]) => path.endsWith(entry.file) && source.replace(/\s+/g, ' ').includes(entry.text),
        ),
    )
    expect(stale).toEqual([])
  })
})
