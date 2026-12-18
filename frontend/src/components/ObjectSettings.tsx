import type { ReactNode } from 'react'

import type { ResourceDescribeResult, ResourceField, ResourceList } from '../api/types'
import { EmptyState, Panel, Row, Table, Th } from './primitives'

/*
 * The Overview of a kind this console has no picture for: a Gateway, a Role, a
 * StorageClass, anything a CRD brings. It draws what the object is set to, off
 * the describe already on screen, so no kind opens on an empty page and none
 * has to be taught first.
 */

/** Past this many columns a table stops being readable and a row becomes pairs. */
const MAX_COLUMNS = 6

/** The status is context here; the Describe tab has all of it. */
const MAX_STATUS = 12

/** The columns a list needs: every path any of its rows carries, as first seen. */
function listColumns(list: ResourceList): string[] {
  return [...new Set(list.rows.flatMap((row) => row.map((field) => field.path)))]
}

export function ObjectSettings({ describe }: { describe: ResourceDescribeResult }) {
  const lists = describe.spec_lists ?? []
  const drawn = new Set(lists.map((list) => list.path))
  const fields = describe.spec_summary.filter((field) => !drawn.has(field.path))
  const status = describe.status_summary
  const empty =
    fields.length === 0 &&
    lists.length === 0 &&
    status.length === 0 &&
    describe.conditions.length === 0

  if (empty) {
    return (
      <div className="card">
        <EmptyState title="Nothing configured" />
      </div>
    )
  }

  return (
    <>
      {fields.length > 0 ? (
        <Panel title="Configuration">
          <Pairs fields={fields} />
          {describe.spec_truncated ? <Cut>Only the first fields. YAML has the rest.</Cut> : null}
        </Panel>
      ) : null}
      {lists.map((list) => (
        <Panel key={list.path} title={list.path} eyebrow={String(list.total)}>
          <ListRows list={list} />
          {list.total > list.rows.length ? (
            <Cut>
              First {list.rows.length} of {list.total}. YAML has the rest.
            </Cut>
          ) : null}
        </Panel>
      ))}
      {status.length > 0 ? (
        <Panel title="Status">
          <Pairs fields={status.slice(0, MAX_STATUS)} />
          {status.length > MAX_STATUS ? (
            <Cut>{status.length - MAX_STATUS} more under Describe.</Cut>
          ) : null}
        </Panel>
      ) : null}
    </>
  )
}

function Cut({ children }: { children: ReactNode }) {
  return (
    <p className="border-t border-line-soft px-5 py-2 text-meta text-muted">{children}</p>
  )
}

function Pairs({ fields }: { fields: ResourceField[] }) {
  return (
    <dl className="grid grid-cols-[repeat(auto-fill,minmax(min(220px,100%),1fr))] gap-x-6 gap-y-4 px-5 py-4">
      {fields.map((field) => (
        <div key={field.path} className="min-w-0">
          <dt className="label truncate" title={field.path}>
            {field.path}
          </dt>
          <dd className="line-clamp-3 font-data text-body break-words text-fg" title={field.value}>
            {field.value || '""'}
          </dd>
        </div>
      ))}
    </dl>
  )
}

function ListRows({ list }: { list: ResourceList }) {
  const columns = listColumns(list)

  if (columns.length > MAX_COLUMNS) {
    return (
      <ol className="flex flex-col divide-y divide-line-soft">
        {list.rows.map((row, index) => (
          <li key={index}>
            <Pairs fields={row} />
          </li>
        ))}
      </ol>
    )
  }

  return (
    <div className="overflow-x-auto">
      <Table className="min-w-[480px]">
        <thead>
          <tr>
            {columns.map((path) => (
              <Th key={path}>{path}</Th>
            ))}
          </tr>
        </thead>
        <tbody>
          {list.rows.map((row, index) => (
            <Row key={index}>
              {columns.map((path) => {
                const value = row.find((field) => field.path === path)?.value
                return (
                  <td key={path} className="px-5 py-2.5 align-top font-data break-words text-fg">
                    {value === undefined ? <span className="text-faint">-</span> : value || '""'}
                  </td>
                )
              })}
            </Row>
          ))}
        </tbody>
      </Table>
    </div>
  )
}
