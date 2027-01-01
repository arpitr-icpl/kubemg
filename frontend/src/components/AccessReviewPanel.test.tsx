/**
 * @vitest-environment jsdom
 */
import { cleanup, render, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import type { Cluster } from '../api/types'
import { ALL_NAMESPACES } from '../lib/resources'
import { AccessReviewPanel } from './AccessReviewPanel'

// The groups a call carries depend on its namespace, so the identity the review
// is asked about has to be the one for the namespace on screen.
const asked = vi.hoisted(() => [] as unknown[][])
vi.mock('../api/client', async (original) => ({
  ...(await original<typeof import('../api/client')>()),
  fetchGrantIdentity: (...args: unknown[]) => {
    asked.push(args)
    return new Promise(() => {})
  },
  fetchAccessReviewVerbs: async () => [],
}))

afterEach(cleanup)

it('asks who the caller is in the namespace on screen', async () => {
  const cluster = { id: 7, name: 'prod' } as Cluster
  const { rerender } = render(<AccessReviewPanel cluster={cluster} namespace="a" />)
  rerender(<AccessReviewPanel cluster={cluster} namespace={ALL_NAMESPACES} />)
  await waitFor(() => expect(asked).toEqual([[7, 'a'], [7, undefined]]))
})
