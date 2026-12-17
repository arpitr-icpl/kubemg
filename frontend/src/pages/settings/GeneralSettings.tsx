import { useCallback, useEffect, useState } from 'react'
import type { FormEvent } from 'react'
import { RotateCcw } from 'lucide-react'
import { errorMessage, fetchSettings, updateSettings } from '../../api/client'
import type { KubeconfigIssuance, MFAEnforcement, SettingsResponse } from '../../api/types'
import { Button, Field, Notice, Panel, Select, TextInput } from '../../components/primitives'
import { settingSource } from '../../lib/settings'
import { SettingsAside, SettingsLayout } from '../../components/settings/SettingsLayout'
import { useUnsavedGuard } from '../../lib/unsavedGuard'

/** The ceiling the build refuses to go past, whatever is typed here. It matches
    k8s.MaxTTL on the server, which enforces it — this copy only keeps the form
    from offering a value that would come back refused. */
const MAX_CEILING_HOURS = 90 * 24

/** The rate limit's bounds, mirroring the server's. There is no value that
    turns it off: the top of the range is what "out of the way" looks like. */
const MAX_RATE_PER_SECOND = 10000
const MAX_RATE_BURST = 100000

/** The words for each enforcement policy, in the order the select offers them. */
const MFA_POLICY: { value: MFAEnforcement; label: string; reach: string }[] = [
  { value: 'off', label: 'Optional', reach: 'Nobody is made to.' },
  {
    value: 'admins',
    label: 'Administrators',
    reach: 'Set up at next sign-in.',
  },
  {
    value: 'all',
    label: 'Everyone',
    reach: 'Every local and LDAP account sets one up at next sign-in.',
  },
]

/** GeneralSettings owns three server-wide decisions: where a target cluster
    reaches this KubeMG, how long a credential it hands out may live, and whose
    password sign-in also needs a second factor. */
export function GeneralSettings() {
  const [settings, setSettings] = useState<SettingsResponse | null>(null)
  const [publicUrl, setPublicUrl] = useState('')
  // Blank means "use the default", so the form state is the override rather
  // than the value — the same reason audit retention is edited as a string.
  const [ceiling, setCeiling] = useState('')
  const [mfaPolicy, setMfaPolicy] = useState<MFAEnforcement>('off')
  const [cliHours, setCliHours] = useState('')
  const [issuance, setIssuance] = useState<KubeconfigIssuance>('allowed')
  const [passwordDays, setPasswordDays] = useState('')
  const [ratePerSecond, setRatePerSecond] = useState('')
  const [rateBurst, setRateBurst] = useState('')
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [saved, setSaved] = useState(false)

  const load = useCallback(async () => {
    try {
      const next = await fetchSettings()
      setSettings(next)
      setPublicUrl(next.overrides.public_url)
      setCeiling(ceilingDraft(next))
      setMfaPolicy(next.effective.mfa_enforcement || 'off')
      setCliHours(cliHoursDraft(next))
      setIssuance(next.effective.kubeconfig_issuance || 'allowed')
      setPasswordDays(passwordDaysDraft(next))
      setRatePerSecond(overrideDraft(next.overrides.proxy_rate_limit_per_second))
      setRateBurst(overrideDraft(next.overrides.proxy_rate_limit_burst))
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
    // The button stays live; a value that cannot be saved is pointed at here,
    // where its error is already written under the field.
    if (ceilingError !== undefined) {
      document.getElementById('kubeconfig_max_ttl_hours')?.focus()
      return
    }
    if (cliHoursError !== undefined) {
      document.getElementById('cli_session_max_hours')?.focus()
      return
    }
    if (passwordDaysError !== undefined) {
      document.getElementById('password_max_age_days')?.focus()
      return
    }
    if (ratePerSecondError !== undefined) {
      document.getElementById('proxy_rate_limit_per_second')?.focus()
      return
    }
    if (rateBurstError !== undefined) {
      document.getElementById('proxy_rate_limit_burst')?.focus()
      return
    }
    setBusy(true)
    setError(null)
    setSaved(false)
    try {
      const next = await updateSettings({
        public_url: publicUrl.trim(),
        // 0 is how the API says "clear it", which the form shows as an empty box.
        kubeconfig_max_ttl_hours: Number(ceiling.trim()) || 0,
        // Off is stored as the cleared value, so the row says "unset" rather
        // than recording a decision nobody made.
        mfa_enforcement: mfaPolicy === 'off' ? '' : mfaPolicy,
        cli_session_max_hours: Number(cliHours.trim()) || 0,
        kubeconfig_issuance: issuance === 'allowed' ? '' : issuance,
        // Empty is "no expiry", which the API spells 0.
        password_max_age_days: Number(passwordDays.trim()) || 0,
        // Empty is the default, which the API spells 0 — never "off".
        proxy_rate_limit_per_second: Number(ratePerSecond.trim()) || 0,
        proxy_rate_limit_burst: Number(rateBurst.trim()) || 0,
      })
      setSettings(next)
      setPublicUrl(next.overrides.public_url)
      setCeiling(ceilingDraft(next))
      setMfaPolicy(next.effective.mfa_enforcement || 'off')
      setCliHours(cliHoursDraft(next))
      setIssuance(next.effective.kubeconfig_issuance || 'allowed')
      setPasswordDays(passwordDaysDraft(next))
      setRatePerSecond(overrideDraft(next.overrides.proxy_rate_limit_per_second))
      setRateBurst(overrideDraft(next.overrides.proxy_rate_limit_burst))
      setSaved(true)
    } catch (err) {
      setError(errorMessage(err, 'Could not save the settings.'))
    } finally {
      setBusy(false)
    }
  }

  // The server enforces the same bounds; catching it here saves a round trip
  // whose only answer is the number already in the hint.
  const ceilingError =
    ceiling.trim() === '' || withinCeilingBounds(ceiling)
      ? undefined
      : `Enter a whole number of hours between 1 and ${MAX_CEILING_HOURS}, or leave it empty for the default.`

  const cliHoursError =
    cliHours.trim() === '' || withinBounds(cliHours, 1, 720)
      ? undefined
      : 'Enter a whole number of hours between 1 and 720, or leave it empty for the default.'

  const passwordDaysError =
    passwordDays.trim() === '' || withinBounds(passwordDays, 1, 3650)
      ? undefined
      : 'Enter a whole number of days between 1 and 3650, or leave it empty for no expiry.'

  const ratePerSecondError =
    ratePerSecond.trim() === '' || withinBounds(ratePerSecond, 1, MAX_RATE_PER_SECOND)
      ? undefined
      : `Enter a whole number of calls between 1 and ${MAX_RATE_PER_SECOND}, or leave it empty for the default.`

  const rateBurstError =
    rateBurst.trim() === '' || withinBounds(rateBurst, 1, MAX_RATE_BURST)
      ? undefined
      : `Enter a whole number of calls between 1 and ${MAX_RATE_BURST}, or leave it empty for the default.`

  const dirty =
    settings !== null &&
    (publicUrl.trim() !== settings.overrides.public_url ||
      ceiling.trim() !== ceilingDraft(settings) ||
      mfaPolicy !== (settings.effective.mfa_enforcement || 'off') ||
      cliHours.trim() !== cliHoursDraft(settings) ||
      issuance !== (settings.effective.kubeconfig_issuance || 'allowed') ||
      passwordDays.trim() !== passwordDaysDraft(settings) ||
      ratePerSecond.trim() !== overrideDraft(settings.overrides.proxy_rate_limit_per_second) ||
      rateBurst.trim() !== overrideDraft(settings.overrides.proxy_rate_limit_burst))
  useUnsavedGuard(dirty, 'these settings')

  return (
    <SettingsLayout
      title="General settings"
      aside={
        settings ? (
          <>
            <SettingsAside
              label="Server URL in force"
              value={settings.effective.public_url}
              source={settingSource(settings.overrides.public_url, settings.defaults.public_url)}
              reach="New installs and kubeconfigs. Changing the host retires every registered security key."
            />
            <SettingsAside
              label="Longest kubeconfig window"
              value={humanHours(settings.effective.kubeconfig_max_ttl_hours)}
              source={settingSource(settings.overrides.kubeconfig_max_ttl_hours, 0)}
              reach="New credentials only. Issued kubeconfigs keep their window."
            />
            <SettingsAside
              label="Calls per account and cluster"
              value={`${settings.effective.proxy_rate_limit_per_second}/s, bursts of ${settings.effective.proxy_rate_limit_burst}`}
              source={settingSource(
                settings.overrides.proxy_rate_limit_per_second || settings.overrides.proxy_rate_limit_burst,
                0,
              )}
              reach="Takes effect at once. Open streams are never cut off."
            />
            <SettingsAside
              label="Second factor"
              value={MFA_POLICY.find((p) => p.value === (settings.effective.mfa_enforcement || 'off'))?.label ?? 'Optional'}
              source={settingSource(settings.overrides.mfa_enforcement, '')}
              reach="New sign-ins. Open sessions run to expiry."
            />
            <SettingsAside
              label="Password expiry"
              value={
                settings.effective.password_max_age_days > 0
                  ? `Every ${settings.effective.password_max_age_days} days`
                  : 'Never'
              }
              source={settingSource(settings.overrides.password_max_age_days, 0)}
              reach="Takes effect at once. Open sessions past due are held at the change screen."
            />
          </>
        ) : null
      }
      actions={
        settings ? (
          <>
            <Button
              type="button"
              variant="ghost"
              disabled={busy || !dirty}
              onClick={() => {
                setPublicUrl(settings.overrides.public_url)
                setCeiling(ceilingDraft(settings))
                setMfaPolicy(settings.effective.mfa_enforcement || 'off')
                setCliHours(cliHoursDraft(settings))
                setIssuance(settings.effective.kubeconfig_issuance || 'allowed')
                setPasswordDays(passwordDaysDraft(settings))
                setRatePerSecond(overrideDraft(settings.overrides.proxy_rate_limit_per_second))
                setRateBurst(overrideDraft(settings.overrides.proxy_rate_limit_burst))
                setSaved(false)
              }}
            >
              <RotateCcw aria-hidden="true" className="size-4" />
              Discard
            </Button>
            <Button
              type="submit"
              form="general-settings-form"
              variant="primary"
              disabled={busy || !dirty}
            >
              {busy ? 'Saving…' : 'Save settings'}
            </Button>
          </>
        ) : null
      }
    >
      <form
        id="general-settings-form"
        onSubmit={save}
        className="flex min-w-0 flex-col gap-4"
      >
        {error ? <Notice tone="error">{error}</Notice> : null}
        {settings?.warnings.map((warning) => (
          <Notice key={warning} tone="warn">
            {warning}
          </Notice>
        ))}
        {saved && !dirty ? <Notice tone="ok">Saved.</Notice> : null}
        {loading ? <p className="text-body text-muted">Loading…</p> : null}

        {settings ? (
          <Panel
            title="Server address"
            info="Must be routable from inside a target cluster."
            bodyClassName="flex flex-col gap-4 p-4"
          >
            <Field
              label="Server URL"
              htmlFor="public_url"
              hint={`Default ${settings.defaults.public_url}.`}
            >
              <TextInput
                id="public_url"
                className="font-data text-body"
                placeholder={settings.defaults.public_url}
                value={publicUrl}
                onChange={(event) => {
                  setPublicUrl(event.target.value)
                  setSaved(false)
                }}
              />
            </Field>
          </Panel>
        ) : null}

        {settings ? (
          <Panel
            title="Kubeconfig"
            bodyClassName="flex flex-col gap-4 p-4"
          >
            <Field
              label="Longest window (hours)"
              htmlFor="kubeconfig_max_ttl_hours"
              hint={`Hours. Default ${settings.defaults.kubeconfig_max_ttl_hours}.`}
              error={ceilingError}
            >
              <TextInput
                id="kubeconfig_max_ttl_hours"
                type="number"
                min={1}
                max={MAX_CEILING_HOURS}
                step={1}
                inputMode="numeric"
                className="max-w-40 font-data text-body"
                placeholder={String(settings.defaults.kubeconfig_max_ttl_hours)}
                value={ceiling}
                onChange={(event) => {
                  setCeiling(event.target.value)
                  setSaved(false)
                }}
              />
            </Field>
          </Panel>
        ) : null}

        {settings ? (
          <Panel
            title="Command line"
            bodyClassName="flex flex-col gap-4 p-4"
          >
            <Field
              label="A sign-in lasts (hours)"
              htmlFor="cli_session_max_hours"
              hint={`Hours. Default ${settings.defaults.cli_session_max_hours}.`}
              info="Never longer than the kubeconfig window."
              error={cliHoursError}
            >
              <TextInput
                id="cli_session_max_hours"
                type="number"
                min={1}
                max={720}
                step={1}
                inputMode="numeric"
                className="max-w-40 font-data text-body"
                placeholder={String(settings.defaults.cli_session_max_hours)}
                value={cliHours}
                onChange={(event) => {
                  setCliHours(event.target.value)
                  setSaved(false)
                }}
              />
            </Field>
            <Field
              label="Agent-mode kubeconfig files"
              htmlFor="kubeconfig_issuance"
              hint={
                issuance === 'cli_only'
                  ? 'CLI only. Direct-mode clusters are unaffected.'
                  : 'Console and CLI. Direct-mode clusters are unaffected.'
              }
            >
              <Select
                id="kubeconfig_issuance"
                className="w-full max-w-60"
                value={issuance}
                onChange={(event) => {
                  setIssuance(event.target.value as KubeconfigIssuance)
                  setSaved(false)
                }}
              >
                <option value="allowed">Allowed</option>
                <option value="cli_only">CLI only</option>
              </Select>
            </Field>
          </Panel>
        ) : null}

        {settings ? (
          <Panel
            title="Rate limit"
            info="Per account and cluster. A call over budget waits up to two seconds, then gets 429."
            bodyClassName="flex flex-col gap-4 p-4"
          >
            <Field
              label="Calls per second"
              htmlFor="proxy_rate_limit_per_second"
              hint={`Default ${settings.defaults.proxy_rate_limit_per_second}.`}
              info={`The limit cannot be turned off. Maximum ${MAX_RATE_PER_SECOND}.`}
              error={ratePerSecondError}
            >
              <TextInput
                id="proxy_rate_limit_per_second"
                type="number"
                min={1}
                max={MAX_RATE_PER_SECOND}
                step={1}
                inputMode="numeric"
                className="max-w-40 font-data text-body"
                placeholder={String(settings.defaults.proxy_rate_limit_per_second)}
                value={ratePerSecond}
                onChange={(event) => {
                  setRatePerSecond(event.target.value)
                  setSaved(false)
                }}
              />
            </Field>
            <Field
              label="Burst"
              htmlFor="proxy_rate_limit_burst"
              hint={`Default ${settings.defaults.proxy_rate_limit_burst}.`}
              info="Calls allowed at once before the rate applies."
              error={rateBurstError}
            >
              <TextInput
                id="proxy_rate_limit_burst"
                type="number"
                min={1}
                max={MAX_RATE_BURST}
                step={1}
                inputMode="numeric"
                className="max-w-40 font-data text-body"
                placeholder={String(settings.defaults.proxy_rate_limit_burst)}
                value={rateBurst}
                onChange={(event) => {
                  setRateBurst(event.target.value)
                  setSaved(false)
                }}
              />
            </Field>
          </Panel>
        ) : null}

        {settings ? (
          <Panel
            title="Second factor"
            bodyClassName="flex flex-col gap-4 p-4"
          >
            <Field
              label="Required for"
              htmlFor="mfa_enforcement"
              hint={MFA_POLICY.find((p) => p.value === mfaPolicy)?.reach}
            >
              <Select
                id="mfa_enforcement"
                className="w-full max-w-60"
                value={mfaPolicy}
                onChange={(event) => {
                  setMfaPolicy(event.target.value as MFAEnforcement)
                  setSaved(false)
                }}
              >
                {MFA_POLICY.map((policy) => (
                  <option key={policy.value} value={policy.value}>
                    {policy.label}
                  </option>
                ))}
              </Select>
            </Field>
          </Panel>
        ) : null}

        {settings ? (
          <Panel
            title="Password expiry"
            bodyClassName="flex flex-col gap-4 p-4"
          >
            <Field
              label="Passwords expire after (days)"
              htmlFor="password_max_age_days"
              hint="Days. Empty means no expiry."
              error={passwordDaysError}
            >
              <TextInput
                id="password_max_age_days"
                type="number"
                min={1}
                max={3650}
                step={1}
                inputMode="numeric"
                className="max-w-40 font-data text-body"
                placeholder="Never"
                value={passwordDays}
                onChange={(event) => {
                  setPasswordDays(event.target.value)
                  setSaved(false)
                }}
              />
            </Field>
          </Panel>
        ) : null}
      </form>
    </SettingsLayout>
  )
}

function withinCeilingBounds(raw: string): boolean {
  return withinBounds(raw, 1, MAX_CEILING_HOURS)
}

function withinBounds(raw: string, min: number, max: number): boolean {
  const hours = Number(raw)
  return Number.isInteger(hours) && hours >= min && hours <= max
}

/** The policy as the form shows it: 0 (off) is an empty box. */
function passwordDaysDraft(settings: SettingsResponse): string {
  const days = settings.overrides.password_max_age_days
  return days > 0 ? String(days) : ''
}

/** A numeric override as the form shows it: 0 from the API is unset, which is
    an empty box rather than a zero. */
function overrideDraft(value: number): string {
  return value > 0 ? String(value) : ''
}

/** The stored override as the form shows it: 0 from the API is an empty box. */
function cliHoursDraft(settings: SettingsResponse): string {
  const hours = settings.overrides.cli_session_max_hours
  return hours > 0 ? String(hours) : ''
}

/** ceilingDraft is the stored override as the form shows it: 0 from the API
    means unset, which is an empty box rather than a zero. */
function ceilingDraft(settings: SettingsResponse): string {
  const hours = settings.overrides.kubeconfig_max_ttl_hours
  return hours > 0 ? String(hours) : ''
}

/** humanHours says a window the way an operator set it — "90 days" rather than
    "2160 hours", which is not how anyone says a quarter. */
function humanHours(hours: number): string {
  if (hours <= 0) return 'the default'
  if (hours % 24 === 0) {
    const days = hours / 24
    return days === 1 ? '1 day' : `${days} days`
  }
  return hours === 1 ? '1 hour' : `${hours} hours`
}
