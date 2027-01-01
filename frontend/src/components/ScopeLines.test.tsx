/**
 * @vitest-environment jsdom
 */
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it } from 'vitest'

import { ScopeLines } from './ScopeLines'

afterEach(cleanup)

const lines = () => screen.getAllByRole('listitem').map((item) => item.textContent)

it('gives each grant its own line, with its own namespaces and end', () => {
  render(
    <ScopeLines
      access={{
        k8s_role: 'view',
        namespaces: [],
        scopes: [
          {
            role: 'edit',
            namespaces: ['a', 'c'],
            source: 'jit',
            expires_at: new Date(Date.now() + 3_600_000).toISOString(),
          },
          { role: 'view', namespaces: [], source: 'group', expires_at: null },
        ],
      }}
    />,
  )
  expect(lines()).toHaveLength(2)
  expect(lines()[0]).toBe('viewall namespaces')
  expect(lines()[1]).toContain('edita, cends')
})

it('draws the single role of an answer without scopes', () => {
  render(<ScopeLines access={{ k8s_role: 'edit', namespaces: ['shop'] }} />)
  expect(lines()).toEqual(['editshop'])
})

it('says when the access comes from being an administrator', () => {
  const scopes = [{ role: 'cluster-admin', namespaces: [], source: 'admin' }]
  render(<ScopeLines access={{ k8s_role: 'cluster-admin', namespaces: [], scopes }} />)
  expect(lines()).toEqual(['cluster-adminall namespacesas an administrator'])
})
