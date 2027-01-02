/**
 * @vitest-environment jsdom
 */
import { MemoryRouter } from 'react-router'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { fetchClusterCertificates } from '../api/client'
import type { Cluster, ClusterCertificates } from '../api/types'
import { ClustersContext } from '../state/clusters-context'
import { Certificates } from './Certificates'

vi.mock('../api/client', async (original) => ({
  ...(await original<typeof import('../api/client')>()),
  fetchClusterCertificates: vi.fn(),
}))
vi.mock('../components/AppShell', () => ({
  AppShell: ({ actions, children }: { actions: React.ReactNode; children: React.ReactNode }) => (
    <main>
      {actions}
      {children}
    </main>
  ),
}))

const read = vi.mocked(fetchClusterCertificates)
const DAY = 86_400_000
const at = (days: number) => new Date(Date.now() + days * DAY + 60_000).toISOString()

const names = ['clear', 'empty', 'partial', 'missing', 'away', 'late']
const clusters = names.map(
  (name, index) =>
    ({ id: index + 1, name, environment: 'prod', connection_mode: 'agent', agent_attached: true }) as Cluster,
)

const certificates = (over: Partial<ClusterCertificates>): ClusterCertificates => ({
  available: true,
  scoped: false,
  days: 30,
  counts: {},
  total: 0,
  items: [],
  ...over,
})

const ANSWERS: Record<number, () => Promise<ClusterCertificates>> = {
  1: () => Promise.resolve(certificates({ scoped: true, counts: { fine: 3, renews: 1 }, total: 4 })),
  2: () => Promise.resolve(certificates({})),
  3: () => Promise.resolve(certificates({ counts: { fine: 2000 }, total: 2000, truncated: true })),
  4: () => Promise.resolve(certificates({ available: false, reason: 'cert-manager is not installed' })),
  5: () =>
    Promise.reject({ isAxiosError: true, response: { data: { error: 'the agent is not connected' } } }),
  6: () =>
    Promise.resolve(
      certificates({
        counts: { renewal_late: 1, expiring: 60 },
        total: 61,
        items: [
          {
            namespace: 'shop',
            name: 'web',
            state: 'renewal_late',
            not_after: at(12),
            renewal_time: at(-4),
            names: ['a.example.com'],
            name_count: 3,
            issuer: 'ca',
          },
          {
            namespace: 'shop',
            name: 'manual',
            state: 'expiring',
            not_after: at(20),
            names: ['m.example.com'],
            name_count: 1,
            issuer: 'ca',
          },
        ],
      }),
    ),
}

beforeEach(() => {
  read.mockReset()
  read.mockImplementation((id) => ANSWERS[id]())
})
afterEach(cleanup)

async function draw() {
  render(
    <MemoryRouter>
      <ClustersContext.Provider
        value={{ clusters, loading: false, error: null, selected: null, select: () => {}, reload: async () => {} }}
      >
        <Certificates />
      </ClustersContext.Provider>
    </MemoryRouter>,
  )
  await settled()
}
const settled = () => waitFor(() => expect(screen.getByRole('button', { name: 'Refresh' })).toBeTruthy())
const line = (name: string) => screen.getByRole('link', { name }).closest('tr')?.textContent

it('never draws what it could not read as nothing expiring', async () => {
  await draw()
  expect(line('missing')).toContain('Unknowncert-manager is not installed')
  expect(line('away')).toContain('Unknownthe agent is not connected')
  expect(line('partial')).toContain('UnknownOnly the first 2000 were read')
  expect(line('empty')).toContain('No certificates')
  const tile = (label: string) => screen.getAllByText(label)[0].parentElement?.textContent
  expect(tile('Need attention')).toMatch(/1/)
  expect(tile('Unknown')).toMatch(/3/)
  expect(tile('Clear')).toMatch(/1.*1 without certificates/)
})

it('counts a certificate that renews by itself as no problem', async () => {
  await draw()
  expect(line('clear')).toContain('None expiring')
  expect(line('clear')).toContain('1 renews by itself')
  expect(line('clear')).toContain('Your namespaces only')
})

it('puts problems first, then what is unknown', async () => {
  await draw()
  const order = screen.getAllByRole('link').map((link) => link.textContent)
  expect(order).toEqual(['late', 'partial', 'missing', 'away', 'clear', 'empty'])
})

it('lists the certificates and why each one is there', async () => {
  await draw()
  expect(line('late')).toContain('1 renewal late, 60 expiring soon')
  fireEvent.click(screen.getByRole('button', { name: 'Certificates on late' }))
  const link = screen.getByRole('link', { name: 'shop/web' })
  expect(link.getAttribute('href')).toBe('/clusters/6/crd:cert-manager.io/v1/certificates?ns=shop')
  const web = within(link.closest('tr') as HTMLTableRowElement)
  expect(web.getByText('in 12 days')).toBeTruthy()
  expect(web.getByText('a.example.com and 2 more')).toBeTruthy()
  expect(web.getByText('Renewal was due 3 days ago')).toBeTruthy()
  expect(screen.getByText('No renewal is planned before it expires')).toBeTruthy()
  expect(screen.getByText('59 more')).toBeTruthy()
})

it('asks every cluster again for another window', async () => {
  await draw()
  fireEvent.change(screen.getByLabelText('Expires within'), { target: { value: '7' } })
  await waitFor(() => expect(read).toHaveBeenCalledTimes(12))
  expect(read).toHaveBeenLastCalledWith(6, 7)
  await settled()
})
