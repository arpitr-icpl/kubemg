/**
 * @vitest-environment jsdom
 */
import { act, cleanup, render } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import type { User } from '../api/types'
import { AuthProvider } from './AuthProvider'
import { useAuth } from './auth-context'
import type { AuthState } from './auth-context'

const server = vi.hoisted(() => ({ me: vi.fn(), token: null as string | null }))
const account = { id: 1, username: 'dana', role: 'user' } as unknown as User

vi.mock('../api/client', () => ({
  fetchMe: () => server.me(),
  fetchSetupState: async () => ({ required: false }),
  login: async () => ({ token: 'new', user: account }),
  readToken: () => server.token,
  writeToken: (token: string | null) => {
    server.token = token
  },
  setPasswordChangeRequiredHandler: () => {},
  setUnauthorizedHandler: () => {},
}))

afterEach(() => {
  cleanup()
  server.token = null
  server.me.mockReset()
})

let auth: AuthState
function Probe() {
  auth = useAuth()
  return null
}
async function start() {
  await act(async () => {
    render(
      <AuthProvider>
        <Probe />
      </AuthProvider>,
    )
  })
}

it('knows what the account holds before it is signed in, and keeps it after an edit', async () => {
  server.me.mockResolvedValue({ ...account, application_access: true, cluster_access: false })
  await start()
  await act(async () => void (await auth.signIn('dana', 'secret')))
  expect(auth.user).toMatchObject({ application_access: true, cluster_access: false })

  await act(async () => auth.replaceUser({ ...account, email: 'dana@example.test' }))
  expect(auth.user).toMatchObject({
    email: 'dana@example.test',
    application_access: true,
    cluster_access: false,
  })
})

it('still signs in when that read fails', async () => {
  server.me.mockRejectedValue(new Error('timeout'))
  await start()
  await act(async () => void (await auth.signIn('dana', 'secret')))
  expect(auth.user).toEqual(account)
})
