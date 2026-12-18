import { describe, expect, it } from 'vitest'

import { pageWidth } from './pageWidth'

const sources = import.meta.glob('../{pages,components/settings}/**/*.tsx', {
  query: '?raw',
  import: 'default',
  eager: true,
}) as Record<string, string>

describe('pageWidth', () => {
  it('is wide where a cluster is listed', () => {
    for (const path of ['explore/pods', 'events', 'alerts', 'capacity', 'waste', 'gitops', 'security', 'audit', 'vulnerabilities', 'namespaces/shop'])
      expect(pageWidth(`/clusters/3/${path}`), path).toBe('wide')
  })

  it('is centred everywhere else', () => {
    for (const path of [
      '/',
      '/clusters/3',
      '/clusters/3/dashboard',
      '/clusters/3/integrations',
      '/clusters/new',
      '/admin/audit',
      '/admin/users/4',
      '/admin/settings/general',
      '/me/access',
    ])
      expect(pageWidth(path), path).toBe('centred')
  })

  // A page that caps itself again is how the settings came to stop short of
  // their own Save button.
  it('is not narrowed again by a settings page', () => {
    const capped = Object.entries(sources)
      .filter(([file, source]) => /\/settings\//.test(file) && /max-w-\dxl/.test(source))
      .map(([file]) => file)
    expect(capped).toEqual([])
  })
})
