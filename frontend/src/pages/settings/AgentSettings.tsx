import { useCallback, useEffect, useState } from 'react'
import type { FormEvent } from 'react'
import { RotateCcw } from 'lucide-react'
import { errorMessage, fetchSettings, updateSettings } from '../../api/client'
import type { SettingsResponse } from '../../api/types'
import { Button, Field, InfoTip, Notice, Panel, TextInput } from '../../components/primitives'
import { SettingsGrid, SettingsLayout } from '../../components/settings/SettingsLayout'
import { useUnsavedGuard } from '../../lib/unsavedGuard'

type Draft = {
  agent_image: string
  agent_namespace: string
  agent_image_pull_secret: string
  shell_enabled: boolean
  shell_image: string
  shell_idle_timeout_minutes: string
  shell_max_lifetime_hours: string
  debug_image: string
}

function draftOf(settings: SettingsResponse): Draft {
  return {
    agent_image: settings.overrides.agent_image,
    agent_namespace: settings.overrides.agent_namespace,
    agent_image_pull_secret: settings.overrides.agent_image_pull_secret,
    // The switch has no "unset": what the server reports as effective is what
    // the box is showing, and a server with no image reports it off.
    shell_enabled: settings.effective.shell_enabled,
    shell_image: settings.overrides.shell_image,
    shell_idle_timeout_minutes: numberField(settings.overrides.shell_idle_timeout_minutes),
    shell_max_lifetime_hours: numberField(settings.overrides.shell_max_lifetime_hours),
    debug_image: settings.overrides.debug_image,
  }
}

/** An unset numeric override is 0 on the wire and an empty box on screen: the
    field's placeholder is what says which default is in force. */
function numberField(value: number): string {
  return value > 0 ? String(value) : ''
}

/** AgentSettings owns what gets installed into a cluster: the image and the
    namespace every generated manifest carries. */
export function AgentSettings() {
  const [settings, setSettings] = useState<SettingsResponse | null>(null)
  const [draft, setDraft] = useState<Draft>({
    agent_image: '',
    agent_namespace: '',
    agent_image_pull_secret: '',
    shell_enabled: false,
    shell_image: '',
    shell_idle_timeout_minutes: '',
    shell_max_lifetime_hours: '',
    debug_image: '',
  })
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [saved, setSaved] = useState(false)

  const load = useCallback(async () => {
    try {
      const next = await fetchSettings()
      setSettings(next)
      setDraft(draftOf(next))
      setError(null)
    } catch (err) {
      setError(errorMessage(err, 'Could not load the settings.'))
    } finally {
      setLoading(false)
    }
  }, [])

  useEffect(() => {
    void load()
  }, [load])

  async function save(event: FormEvent<HTMLFormElement>) {
    event.preventDefault()
    setBusy(true)
    setError(null)
    setSaved(false)
    try {
      const next = await updateSettings({
        agent_image: draft.agent_image.trim(),
        agent_namespace: draft.agent_namespace.trim(),
        agent_image_pull_secret: draft.agent_image_pull_secret.trim(),
        shell_enabled: draft.shell_enabled,
        shell_image: draft.shell_image.trim(),
        // 0 clears an override back to the build's default, the rule every
        // numeric setting here follows.
        shell_idle_timeout_minutes: Number(draft.shell_idle_timeout_minutes.trim()) || 0,
        shell_max_lifetime_hours: Number(draft.shell_max_lifetime_hours.trim()) || 0,
        debug_image: draft.debug_image.trim(),
      })
      setSettings(next)
      setDraft(draftOf(next))
      setSaved(true)
    } catch (err) {
      setError(errorMessage(err, 'Could not save the settings.'))
    } finally {
      setBusy(false)
    }
  }

  function set(key: keyof Draft, value: string | boolean) {
    setDraft((current) => ({ ...current, [key]: value }))
    setSaved(false)
  }

  const dirty =
    settings !== null &&
    (draft.agent_image.trim() !== settings.overrides.agent_image ||
      draft.agent_namespace.trim() !== settings.overrides.agent_namespace ||
      draft.agent_image_pull_secret.trim() !== settings.overrides.agent_image_pull_secret ||
      draft.shell_enabled !== settings.effective.shell_enabled ||
      draft.shell_image.trim() !== settings.overrides.shell_image ||
      draft.shell_idle_timeout_minutes.trim() !==
        numberField(settings.overrides.shell_idle_timeout_minutes) ||
      draft.shell_max_lifetime_hours.trim() !==
        numberField(settings.overrides.shell_max_lifetime_hours) ||
      draft.debug_image.trim() !== settings.overrides.debug_image)
  useUnsavedGuard(dirty, 'these settings')

  return (
    <SettingsLayout
      title="Agent"
      actions={
        settings ? (
          <>
            <Button
              type="button"
              variant="ghost"
              disabled={busy || !dirty}
              onClick={() => {
                setDraft(draftOf(settings))
                setSaved(false)
              }}
            >
              <RotateCcw aria-hidden="true" className="size-4" />
              Discard
            </Button>
            <Button type="submit" form="agent-settings-form" variant="primary" disabled={busy || !dirty}>
              {busy ? 'Saving…' : 'Save settings'}
            </Button>
          </>
        ) : null
      }
    >
      <form id="agent-settings-form" onSubmit={save} className="flex min-w-0 flex-col gap-4">
        {error ? <Notice tone="error">{error}</Notice> : null}
        {settings?.warnings.map((warning) => (
          <Notice key={warning} tone="warn">
            {warning}
          </Notice>
        ))}
        {saved && !dirty ? <Notice tone="ok">Saved.</Notice> : null}
        {loading ? <p className="text-body text-muted">Loading…</p> : null}

        {settings ? (
          <>
            <SettingsGrid>
            <Panel
              title="Agent install"
              bodyClassName="flex flex-col gap-4 p-4"
            >
              <Field
                label="Agent image"
                htmlFor="agent_image"
                hint={draft.agent_image.trim() ? `Default ${settings.defaults.agent_image}` : undefined}
              >
                <TextInput
                  id="agent_image"
                  className="font-data text-body"
                  placeholder={settings.defaults.agent_image}
                  value={draft.agent_image}
                  onChange={(event) => set('agent_image', event.target.value)}
                />
              </Field>

              <Field
                label="Agent namespace"
                htmlFor="agent_namespace"
                hint={draft.agent_namespace.trim() ? `Default ${settings.defaults.agent_namespace}` : undefined}
              >
                <TextInput
                  id="agent_namespace"
                  className="font-data text-body"
                  placeholder={settings.defaults.agent_namespace}
                  value={draft.agent_namespace}
                  onChange={(event) => set('agent_namespace', event.target.value)}
                />
              </Field>

              <Field
                label="Image pull secret"
                htmlFor="agent_image_pull_secret"
                hint="A docker-registry Secret name, or empty."
              >
                <TextInput
                  id="agent_image_pull_secret"
                  className="font-data text-body"
                  placeholder={settings.defaults.agent_image_pull_secret || 'none'}
                  value={draft.agent_image_pull_secret}
                  onChange={(event) => set('agent_image_pull_secret', event.target.value)}
                />
              </Field>
            </Panel>

            {/* The browser shell lives on this page rather than beside the
                audit switches: it is a second thing KubeMG runs on somebody
                else's cluster, and the questions it raises — which image, how
                long it lives — are the agent's questions. */}
            <Panel
              title="Browser shell"
              className="xl:row-span-2"
              bodyClassName="flex flex-col gap-4 p-4"
            >
              <span className="flex items-start gap-1">
                <label className="flex items-start gap-2.5">
                  <input
                    type="checkbox"
                    className="mt-0.5 size-4 accent-[var(--color-accent)]"
                    checked={draft.shell_enabled}
                    disabled={!settings.defaults.shell_enabled}
                    onChange={(event) => set('shell_enabled', event.target.checked)}
                  />
                  <span className="min-w-0">
                    <span className="text-body text-fg">Offer a browser shell on agent-mode clusters</span>
                    {/* A warning stays on the page; the explanation is a hover away. */}
                    {settings.defaults.shell_enabled ? null : (
                      <span className="mt-0.5 block text-meta text-warn">
                        No shell image is set, so there is nothing to run.
                      </span>
                    )}
                  </span>
                </label>
                <InfoTip
                  label="About the browser shell"
                  tip="Off refuses new shells and leaves running ones alone."
                />
              </span>

              <Field
                label="Shell image"
                htmlFor="shell_image"
                hint={draft.shell_image.trim() ? `Default ${settings.defaults.shell_image || 'the build image'}` : undefined}
              >
                <TextInput
                  id="shell_image"
                  className="font-data text-body"
                  placeholder={settings.defaults.shell_image}
                  value={draft.shell_image}
                  onChange={(event) => set('shell_image', event.target.value)}
                />
              </Field>

              <Field
                label="Idle timeout (minutes)"
                htmlFor="shell_idle_timeout_minutes"
                hint={draft.shell_idle_timeout_minutes.trim() ? `Default ${settings.defaults.shell_idle_timeout_minutes}` : undefined}
              >
                <TextInput
                  id="shell_idle_timeout_minutes"
                  inputMode="numeric"
                  placeholder={String(settings.defaults.shell_idle_timeout_minutes)}
                  value={draft.shell_idle_timeout_minutes}
                  onChange={(event) => set('shell_idle_timeout_minutes', event.target.value)}
                />
              </Field>

              <Field
                label="Maximum lifetime (hours)"
                htmlFor="shell_max_lifetime_hours"
                hint={draft.shell_max_lifetime_hours.trim() ? `Default ${settings.defaults.shell_max_lifetime_hours}` : undefined}
                info="Capped by the kubeconfig ceiling."
              >
                <TextInput
                  id="shell_max_lifetime_hours"
                  inputMode="numeric"
                  placeholder={String(settings.defaults.shell_max_lifetime_hours)}
                  value={draft.shell_max_lifetime_hours}
                  onChange={(event) => set('shell_max_lifetime_hours', event.target.value)}
                />
              </Field>
            </Panel>

            {/* Its own panel rather than a field on the shell one: a debug
                container is not the browser shell, has no enable switch of its
                own, and applies to a cluster's pods rather than to a session
                KubeMG runs on its behalf. */}
            <Panel
              title="Debug container"
              bodyClassName="flex flex-col gap-4 p-4"
            >

              <Field
                label="Debug image"
                htmlFor="debug_image"
                hint={draft.debug_image.trim() ? `Default ${settings.defaults.debug_image || 'the build default'}` : undefined}
              >
                <TextInput
                  id="debug_image"
                  className="font-data text-body"
                  placeholder={settings.defaults.debug_image}
                  value={draft.debug_image}
                  onChange={(event) => set('debug_image', event.target.value)}
                />
              </Field>
            </Panel>
            </SettingsGrid>

            <Notice tone="info">
              A change applies to new install commands. Re-apply the manifest to update running agents.
            </Notice>
          </>
        ) : null}
      </form>
    </SettingsLayout>
  )
}
