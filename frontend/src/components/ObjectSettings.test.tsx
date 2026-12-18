/**
 * @vitest-environment jsdom
 */
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'

import type { ResourceDescribeResult } from '../api/types'
import { ObjectSettings } from './ObjectSettings'

afterEach(cleanup)

const describeOf = (over: Partial<ResourceDescribeResult>): ResourceDescribeResult => ({
  kind: 'Gateway',
  name: 'public',
  created_at: '2026-10-02T22:42:41Z',
  conditions: [],
  spec_summary: [],
  status_summary: [],
  events: [],
  events_available: true,
  ...over,
})

it('draws a gateway as its servers rather than as a count of them', () => {
  render(
    <ObjectSettings
      describe={describeOf({
        spec_summary: [
          { path: 'selector.istio', value: 'ingressgateway' },
          { path: 'servers', value: '2 items' },
        ],
        spec_lists: [
          {
            path: 'servers',
            total: 25,
            rows: [
              [
                { path: 'hosts', value: 'shop.test' },
                { path: 'port.number', value: '80' },
              ],
              [
                { path: 'hosts', value: '*' },
                { path: 'tls.mode', value: 'SIMPLE' },
              ],
            ],
          },
        ],
      })}
    />,
  )
  expect(screen.getByText('ingressgateway')).toBeTruthy()
  expect(screen.queryByText('2 items')).toBeNull()
  expect(screen.getAllByRole('columnheader').map((th) => th.textContent)).toEqual([
    'hosts',
    'port.number',
    'tls.mode',
  ])
  expect(screen.getByText('shop.test')).toBeTruthy()
  expect(screen.getByText('First 2 of 25. YAML has the rest.')).toBeTruthy()
})

it('says so rather than opening on an empty page', () => {
  render(<ObjectSettings describe={describeOf({})} />)
  expect(screen.getByText('Nothing configured')).toBeTruthy()
})
