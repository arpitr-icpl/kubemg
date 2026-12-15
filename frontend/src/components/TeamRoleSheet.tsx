import { useMemo, useState } from 'react'
import { Button, CodeBlock, Field, Notice, Select, Sheet, TextInput } from './primitives'
import {
  TEAM_ROLE_TEMPLATES,
  applyCommand,
  buildTeamRole,
  templateRules,
  teamGroupName,
  type RoleRule,
  type TeamRoleTemplate,
} from '../lib/teamRole'

const list = (value: string) =>
  value
    .split(',')
    .map((part) => part.trim())
    .filter(Boolean)

/**
 * TeamRoleSheet writes the Role and RoleBinding a `custom` group needs on one
 * cluster. It only shows YAML to copy: what the team may do is the cluster's own
 * RBAC, applied by the operator, and KubeMG stores none of it.
 */
export function TeamRoleSheet({
  groupName,
  k8sName,
  clusterName,
  initialNamespaces,
  onClose,
}: {
  groupName: string
  k8sName: string
  clusterName: string
  /** The grant's own namespaces, offered as the starting point. */
  initialNamespaces: string[]
  onClose: () => void
}) {
  const [template, setTemplate] = useState<TeamRoleTemplate>('shell')
  const [names, setNames] = useState('')
  const [namespaces, setNamespaces] = useState(initialNamespaces.join(', '))
  const [roleName, setRoleName] = useState(`${k8sName || 'team'}-shell`)
  const [rules, setRules] = useState<RoleRule[]>(() => templateRules('shell'))

  function pickTemplate(next: TeamRoleTemplate) {
    setTemplate(next)
    setRules(templateRules(next, list(names)))
    setRoleName(`${k8sName || 'team'}-${next === 'blank' ? 'custom' : next}`)
  }

  function changeNames(value: string) {
    setNames(value)
    setRules(templateRules(template, list(value)))
  }

  function editRule(index: number, patch: Partial<RoleRule>) {
    setRules((current) => current.map((rule, i) => (i === index ? { ...rule, ...patch } : rule)))
  }

  const result = useMemo(
    () => buildTeamRole({ k8sName, roleName, namespaces: list(namespaces), rules }),
    [k8sName, roleName, namespaces, rules],
  )

  return (
    <Sheet
      eyebrow="Custom role"
      title={`${groupName} on ${clusterName}`}
      onClose={onClose}
      width="lg"
      footer={
        <Button type="button" variant="ghost" onClick={onClose}>
          Close
        </Button>
      }
    >
      <Notice tone="info">
        KubeMG only writes this for you. Apply it to the cluster yourself; the team gets exactly what it grants, and
        removing someone from the group removes their access with no change on the cluster. The Role is bound to{' '}
        <code>{k8sName ? teamGroupName(k8sName) : 'the group, once it has a Kubernetes name'}</code>.
      </Notice>

      <Field label="Start from" htmlFor="role-template" hint={TEAM_ROLE_TEMPLATES.find((t) => t.key === template)?.hint}>
        <Select
          id="role-template"
          value={template}
          onChange={(event) => pickTemplate(event.target.value as TeamRoleTemplate)}
        >
          {TEAM_ROLE_TEMPLATES.map((t) => (
            <option key={t.key} value={t.key}>
              {t.label}
            </option>
          ))}
        </Select>
      </Field>

      {template !== 'blank' ? (
        <Field
          label="Resource names"
          htmlFor="role-names"
          hint="Comma-separated. The pods or Deployments the team may act on. Leave empty for every one in the namespaces."
        >
          <TextInput id="role-names" value={names} onChange={(event) => changeNames(event.target.value)} />
        </Field>
      ) : null}

      <Field
        label="Namespaces"
        htmlFor="role-namespaces"
        hint="Comma-separated. One Role and RoleBinding is written for each. Empty writes a ClusterRole."
      >
        <TextInput id="role-namespaces" value={namespaces} onChange={(event) => setNamespaces(event.target.value)} />
      </Field>

      <Field label="Role name" htmlFor="role-name">
        <TextInput id="role-name" value={roleName} onChange={(event) => setRoleName(event.target.value)} />
      </Field>

      <div className="flex flex-col gap-3">
        <span className="label">Rules</span>
        {rules.map((rule, index) => (
          <div key={index} className="grid grid-cols-2 gap-2 rounded-card border border-line-soft p-3">
            <Field label="API groups" htmlFor={`rule-${index}-groups`} hint='"" is the core group.'>
              <TextInput
                id={`rule-${index}-groups`}
                value={rule.apiGroups.map((g) => (g === '' ? '""' : g)).join(', ')}
                onChange={(event) =>
                  editRule(index, { apiGroups: list(event.target.value).map((g) => (g === '""' ? '' : g)) })
                }
              />
            </Field>
            <Field label="Resources" htmlFor={`rule-${index}-resources`}>
              <TextInput
                id={`rule-${index}-resources`}
                value={rule.resources.join(', ')}
                onChange={(event) => editRule(index, { resources: list(event.target.value) })}
              />
            </Field>
            <Field label="Verbs" htmlFor={`rule-${index}-verbs`}>
              <TextInput
                id={`rule-${index}-verbs`}
                value={rule.verbs.join(', ')}
                onChange={(event) => editRule(index, { verbs: list(event.target.value) })}
              />
            </Field>
            <Field label="Names" htmlFor={`rule-${index}-names`}>
              <TextInput
                id={`rule-${index}-names`}
                value={rule.resourceNames.join(', ')}
                onChange={(event) => editRule(index, { resourceNames: list(event.target.value) })}
              />
            </Field>
            <div className="col-span-2 flex justify-end">
              <Button
                type="button"
                variant="ghost"
                onClick={() => setRules((current) => current.filter((_, i) => i !== index))}
              >
                Remove rule
              </Button>
            </div>
          </div>
        ))}
        <div>
          <Button
            type="button"
            variant="ghost"
            onClick={() =>
              setRules((current) => [...current, { apiGroups: [''], resources: [], verbs: [], resourceNames: [] }])
            }
          >
            Add a rule
          </Button>
        </div>
      </div>

      {result.errors.map((message) => (
        <Notice key={message} tone="error">
          {message}
        </Notice>
      ))}
      {result.warnings.map((warning) => (
        <Notice key={warning.code} tone="warn">
          {warning.message}
        </Notice>
      ))}

      {result.yaml ? (
        <>
          <CodeBlock label="Role and binding" value={result.yaml} />
          <CodeBlock label="Apply it" value={applyCommand()} />
        </>
      ) : null}
    </Sheet>
  )
}
