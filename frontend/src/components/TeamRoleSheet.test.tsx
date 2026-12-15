// @vitest-environment jsdom
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'
import { TeamRoleSheet } from './TeamRoleSheet'

function open(k8sName = 'sdl', namespaces = ['payments']) {
  return render(
    <TeamRoleSheet
      groupName="SDL team"
      k8sName={k8sName}
      clusterName="prod-eu"
      initialNamespaces={namespaces}
      onClose={() => {}}
    />,
  )
}

describe('TeamRoleSheet', () => {
  it('shows the Role and the binding to the team name, and the apply line', () => {
    open()
    expect(screen.getByText(/kind: RoleBinding/)).toBeTruthy()
    expect(screen.getAllByText(/name: kubemg:g:sdl/).length).toBeGreaterThan(0)
    expect(screen.getByText('kubectl apply -f team-role.yaml')).toBeTruthy()
  })

  it('warns about a shell into every pod until the pods are named', () => {
    open()
    expect(screen.getByText(/pods\/exec without resource names/)).toBeTruthy()
    fireEvent.change(screen.getByLabelText('Resource names'), { target: { value: 'sdl-api-0' } })
    expect(screen.queryByText(/pods\/exec without resource names/)).toBeNull()
    expect(screen.getByText(/get new names when they restart/)).toBeTruthy()
  })

  it('writes nothing for a group with no Kubernetes name, and says why', () => {
    open('')
    expect(screen.getByText(/no Kubernetes name yet/)).toBeTruthy()
    expect(screen.queryByText(/kind: Role/)).toBeNull()
  })

  it('writes a ClusterRole when no namespace is chosen', () => {
    open('sdl', [])
    expect(screen.getByText(/kind: ClusterRoleBinding/)).toBeTruthy()
  })
})
