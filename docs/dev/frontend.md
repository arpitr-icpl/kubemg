# Console internals

Vite, React, TypeScript, Tailwind v4, react-router and xterm. In development it
runs as a Vite dev server proxying `/api`; in a production build it is compiled
and embedded into the Go binary, which is why a production install needs no CORS
configuration.

```
frontend/src/
  pages/        one file per route
  components/   sheets, panels, tables, the rail
  lib/          derivations - pure TypeScript, no React
  api/          the axios client and typed calls
  state/        session and cluster context
  index.css     the design tokens
```

## Where logic belongs

`lib/` is pure: no React, no DOM. That is what makes it testable in the `node`
environment and what keeps a derivation from being re-implemented in three
components. The pattern to follow:

| Module | Owns |
|---|---|
| `lib/resources.ts` | The Explore inventory - the fixed kinds, and the CRD sections discovered per cluster |
| `lib/insights.ts` | Pod bucketing by phase and readiness, and the alert list |
| `lib/objectForm.ts` | The seven-kind create form, and the YAML it writes |
| `lib/live.ts` | Polling cadences and the rules for a tick |
| `lib/favorites.ts` | Starred kinds, in browser storage |
| `lib/access.ts` | What the person's grants let the console offer, and in which namespace |

**Every button that writes asks `mayWrite(cluster, namespace, kind)`**, and no
component reads `cluster.k8s_role` to decide one: that field is a summary, and
the role depends on the namespace. Without a namespace the question is about the
cluster, where `edit` counts only for the API groups in `EDIT_COVERS_GROUPS`.
That list copies the agent's `rbac.yaml` by hand and no test ties the two, so
change both together. Where a team group is asserted, `mayWrite` keeps the button
and leaves the answer to the cluster. `holdsEdit` ignores team groups; it is for
the few writes kubemg decides itself, such as a posture acknowledgement. The
helper only spares somebody a refusal, and the server decides every call. It
cannot see a binding made inside the cluster to one person, so those people lose
the button and not the access.

Two details in `resources.ts` that look like edge cases and are not: a CRD family
needs at least two kinds to earn its own sidebar section, a single-kind family
falls to **Other** at the bottom, and discovered sections sit **below** the fixed
inventory and start collapsed. And `crds === null` (discovery still running) is
not `[]` (there are none) - the first waits, the second falls back.

## Reading data

`useCachedQuery` is the read hook. It is deliberately **not** React Query or SWR:
the cache it needs is the same short-TTL, identity-keyed cache the server
implements, and matching it exactly was cheaper than configuring a library into
the same shape.

Live reads (`lib/live.ts`) follow five rules:

- Ticks run **only while somebody is looking**.
- A tick is invisible: it never draws a skeleton.
- A failed tick **keeps what is on screen** and reports staleness.
- A tick does not send `Cache-Control: no-cache`. **Refresh** stays the thing
  that actually asks the cluster.
- A tick **never re-asks a refused read** (`isRefusal`: any 4xx but 408 and
  429). KubeMG records its own refusals in the audit trail, so a page that
  cannot be answered and kept asking would write a row every fifteen seconds
  for every viewer. The refusal stands until the key changes, Refresh asks
  again, or the page is reopened. `useCachedQuery` does this itself; a
  hand-written poller uses `useRefusalHold` and passes `enabled: !refused` to
  `useLiveTick`. Where the answer is known before asking - a cluster-wide
  reading for a namespace-scoped grant (`cluster.namespaces` non-empty), a
  namespace the grant does not name - the page says so and does not read.

A metrics, logs or alerts read asks `useSource` first. It answers from the
cluster's registered datasources, so a cluster without one is told so under the
reading's own title and sent no query: each would be a refused row in the audit
trail, and a frame that flashes before it says nothing is connected.

State reads as a word, never a spinner. The YAML tab, the logs and terminal tab,
the fleet capacity fan-out and the wizard's handshake step are deliberately not
live.

Streaming reads - logs and the terminal - use `fetch` and `WebSocket` against the
proxy URL directly, bypassing axios. `PodTerminal` is **lazy-loaded**, because
xterm is about 290 kB and must not sit in the main bundle.

## Moving between pages

`Deck` is the sidebar, the search bar and the footer. It is mounted once, by
`RequireAuth`, and stays while the page inside it changes. A page draws
`AppShell`, which is only its heading row and body. Do not draw a page's own
chrome around it: what is rebuilt on a click loses its scroll, its folded
sections and its footer, and the reader sees it happen.

Every page is a file of its own, listed in `pages/registry.ts` and fetched when
it is first wanted. A new page is added there, not imported in `App.tsx`;
`registry.test.ts` fails otherwise. Once the open page has settled the rest are
fetched one at a time, administration only for administrators, so the next click
rarely waits. When it does, the page on screen stays until the next is ready.

A tab left open across an upgrade asks for a file the new release does not have.
The server answers 404 rather than the console's HTML, and `PageBoundary` offers
a reload. It does not reload by itself, because that would close a terminal open
in the shell dock.

A skeleton keeps its place from the first frame but shows itself after 120 ms.
Most reads answer sooner, and a skeleton drawn for a tenth of a second is a
flash.

## Surfaces

Every editing surface is a `Sheet`. Widths are `md`, `lg`, `xl`, `2xl` and
`wide` - 520, 680, 900, 1100 pixels and 85vw. A new modal shape is almost always
a `Sheet` that has not been recognised as one.

**It stands in the middle of the screen.** Whatever asks, adds, changes or
removes is a centred dialog, from a replica count to a chart install. `beside`
opens it from the right instead, for the surfaces that are *read* next to the
list they came from: an object's details, an audit record, a diff. A form never
takes it.

**No kind opens on an empty Overview.** One this console has no picture for gets
`ObjectSettings`, which draws the describe's own spec: its values, and its lists
of objects (`spec_lists`) as tables. A new CRD needs nothing written for it.

**A dialog that did what it was asked closes.** The result is said by
`useResult` in the corner, and `followWrite` (`lib/live.ts`) re-reads every live
read on the page at once and again after 3, 10 and 35 seconds, quietly, because
a deleted pod is still shutting down and a scaled one is not scheduled yet. It
stays open only to say what was refused. Call `followWrite` after any write to a
cluster, rather than handing a refresh from one component to the next. A read
too expensive for the live cadence joins with `useAfterWrite`.

Two exceptions exist and both are deliberate. **Cluster registration is a page,
not a drawer** (`/clusters/new`), because it is a five-step process where the
record is created halfway through and steps one and two lock afterwards.
**`ShellDock` mounts above the router**, because inside the app shell it would be
torn down on every navigation - it is not a page and has no address.

There is no third navigation level. A 60-pixel icon rail carries three sections
and opens a 240-pixel panel; anything deeper goes in the page's own panel.

## The design system

The visual language is defined by tokens in `src/index.css`. **Never hard-code a
hex and never add a one-off colour.**

| Token | Value | Role |
|---|---|---|
| ink | `#14161A` | The dark ground |
| bone | `#F2F3EF` | The light ground |
| lime | `#BFF23C` | The **only** interactive accent |
| moss | `#3A4033` | Structure |
| sage / amber / rust | `#7FB069` / `#E8A33D` / `#D1553C` | Semantic state only - never interaction |

Text on lime is **always ink, never white**. The wordmark is always lowercase.
Radii are 12, 8 and 6 pixels for card, control and chip.

Every text tone must clear 4.5:1 on every surface in both light and dark, and
`make frontend-contrast` fails the build if it does not. **Fix a violation by
moving the token, never by adding an exception in a component.**

Charts use the categorical palette `--chart-1` through `--chart-8`. Slot order is
the colour-blindness mechanism: never reorder it and never add a ninth.

Nothing loops. `LinkStatus` uses four static icons for live, direct, down and
idle, With its word the state is a badge - a soft plate in its tone with a hairline
edge. Alone, the glyph is a seal: a solid disc in the state's tone, the glyph in
`on-state` on it, ringed twice in the same tone fading outwards; the neutral
states keep only the rings. There is no travelling pulse and no marquee; the only repeating motion is a
single breathing indicator on a genuinely open stream. The chrome's state
changes - the navigation pill filling, a rail chip on hover - ease over 300 to
500ms on colour and opacity only, and switch off under `prefers-reduced-motion`.

Three typefaces, all self-hosted from `public/fonts`: Inter for the interface and
for data (`font-data` - identifiers and figures; a figure compared down a column
adds `tabular-nums`, which is never set on a name because Inter's widens the
hyphen), Archivo
only for the `kubemg` wordmark, and Commit Mono (`font-mono`) only for code:
YAML, logs, commands, patterns and diff values, where characters have to line up.
Type has seven roles, declared in `index.css` and used by name:

| Role | Size / line | For |
|---|---|---|
| `text-meta` | 12 / 16 | Labels, secondary text, table heads, axes |
| `text-body` | 14 / 20 | Everything read: rows, prose, controls |
| `text-heading` | 16 / 24, 600 | A panel's title |
| `text-title` | 20 / 28, 600 | A page's, sheet's or dialog's title |
| `text-figure` | 24 / 28, 600 | A reading in a tile |
| `text-display` | 28 / 32, 600 | A slab's headline, a gauge |
| `text-code` | 13 / 20 | Commit Mono |

Weights are 400, 500 and 600. `src/typeScale.test.ts` fails on any other size,
on a bold, and on a line height set beside a role.

There are no font CDN calls, and adding one would be a privacy regression rather
than a convenience.

The sidebar is one card floating 12px in from the window: the cluster rail and
the panel side by side. The row you are on fills with the `nav-pill` utility (a
lime gradient with an ink label, lit by `aria-current`), and the row under the
pointer takes a tint of it (`rail-hover`), so only one row reads as current. The
rail's current cluster carries the `rail-arc` corner. The rail holds the first
eight clusters; a **+N** chip under them counts the rest and opens the cluster
switcher. It is solid, and the dashed plus below it registers a cluster.

A page's body has one of two widths, and the address decides which
(`lib/pageWidth.ts`), never the page. A cluster's resource lists, Workloads and
everything under it in the sidebar, are **wide**: they are short of room for
columns. Everything else is **centred** at 1440px: the fleet, Administration and
its settings, your own pages, and the sidebar's Cluster and Insights groups. No page caps itself narrower than its
column; a settings form puts its panels two to a row with `SettingsGrid`.

A dashboard opens on a `slab` - the one dark plate on a page, ink into moss on
both decks, with its own `slab-*` text and state tokens and `Button`'s `slab`
variant for actions on it - and states its facts as `StatTile`s, which take a
tone's soft fill only when the reading is asking for something.
A `StatTile` can also be a link onto what it counts, or a toggle that filters
the list under it, and can carry a bar or a breakdown below its reading.

The console is **quiet by default**. A title is not explained under itself, a
hint does not repeat its label, and no page ends in an essay. The first rule
that matches decides what happens to a sentence:

1. **Visible, at most 20 words**: a refusal or an error with its way out, a
   consequence that cannot be undone, a secret shown once, a required next step,
   a security warning, a partial result, and direct mode's "roles are not
   applied".
2. **Deleted**: the title already says it, or it explains kubemg's internals.
3. **An `InfoTip`, at most 25 words**, with no link and no command, where it
   changes what somebody types or picks.
4. **The manual**, through `AppShell`'s `docs`, which draws a book beside the
   title.

`src/copyBudget.test.ts` counts the words in each of those places and fails on
one over its budget. It also refuses a sentence written directly under a section
title, and more than four words under a tile's figure. An exception is a row in `copyBudget.allow.ts` with its
reason, and that list may only shrink. `Panel` and `AppShell` take no
`description`.

Something empty is an `EmptyState`: a few grey words in the centre ("Not
connected") and at most one button. A page whose address names a cluster it
cannot read draws `ClusterUnavailable`. Secondary facts go in tabs on the page.

A list page (the Administration pages are the pattern) opens on a row of
`StatTile`s counted from the rows it holds, and draws a person as an `Avatar`. A
`Notice` is for something the reader should act on or know right now, and leads
with its tone's glyph.

Every overlay is one family. A `Sheet` is the editing surface; a `Dialog` is a
question with two answers and nothing to type or report back. Both join
the same overlay stack: only the topmost answers Escape and holds Tab, focus
moves in when it opens and back to the opener when it closes. A destructive
`Dialog` is an `alertdialog` and opens on Cancel. Navigation that should look
like a button is a `LinkButton`, never a `Button` inside a `Link`.

Charts are drawn by hand in SVG (`MetricsChart`'s `Plot`): each series is a
line over an area fading from its own slot colour, the latest sample is
marked, gridlines are dashed, and the legend carries each series' latest
reading.

A settings page is one column of `Panel`s. A field shows the default as its
placeholder and an override as its value; `Default N` appears under it only once
it is overridden, and nothing beside the form restates what is in force.

A list page keeps its filters in the query string through `lib/urlState`
(`useUrlText`, `useUrlFlag`, `useUrlList`), so a narrowed list survives a
reload and is a link. Writes replace the history entry and read the address as
it is now, so two in one handler compose. A form with unsaved edits calls
`useUnsavedGuard(dirty)`: leaving the console is asked about by the browser,
and following a link inside it is asked about on the console's own dialog.
A form's submit button stays enabled until the request starts; a field that
cannot be saved is pointed at - its error shown, focus moved to it - when the
form is submitted. A row in a list that can run to hundreds takes the
`defer-row` utility, so the browser skips laying out the rows off screen.

## Testing

```bash
make frontend-test
```

A derivation gets a `.test.ts` beside its module. A component assertion gets a
`.test.tsx` with `@vitest-environment jsdom` in its own docblock - vitest runs
`node` per file by default, so a component test without the docblock fails on
`document`. Anything you would otherwise check by clicking through the console
belongs here instead; see [Building and testing](verify.md#choosing-a-verification-level).
