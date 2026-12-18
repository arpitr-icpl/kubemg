import { describe, expect, it } from 'vitest'

import { CLUSTER_PAGES } from './navigation'
import { pageWidth } from './pageWidth'

const sources = import.meta.glob('../{pages,components/settings}/**/*.tsx', {
  query: '?raw',
  import: 'default',
  eager: true,
}) as Record<string, string>

describe('pageWidth', () => {
  it('is wide for the resource lists', () => {
    for (const path of ['pods', 'deployments', 'helmreleases', 'secrets', 'crd:acme.io/v1/widgets'])
      expect(pageWidth(`/clusters/3/${path}`), path).toBe('wide')
  })

  it('is centred for the Cluster and Insights groups', () => {
    for (const path of [...CLUSTER_PAGES, 'nodes', 'namespaces', 'namespaces/shop'])
      expect(pageWidth(`/clusters/3/${path}`), path).toBe('centred')
  })

  it('is centred everywhere else', () => {
    for (const path of [
      '/',
      '/clusters/3',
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
