/**
 * @vitest-environment jsdom
 */
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { EmptyState } from './primitives'

/* One shape everywhere: what is missing, in grey, and at most one button. */

afterEach(cleanup)

describe('EmptyState', () => {
  it('says what is missing and nothing else', () => {
    render(<EmptyState title="Not connected" />)
    expect(screen.getByText('Not connected').className).toContain('text-muted')
    expect(screen.queryByRole('button')).toBeNull()
    expect(screen.queryByRole('tooltip')).toBeNull()
  })

  it('keeps what the reader needs to go on in sight, and one way out', () => {
    render(
      <EmptyState title="That cluster is not registered" action={<button type="button">Open the fleet</button>}>
        Pick another one.
      </EmptyState>,
    )
    expect(screen.getByText('Pick another one.').tagName).toBe('P')
    expect(screen.getAllByRole('button')).toHaveLength(1)
  })
})
