import { useCallback, useEffect, useState } from 'react'
import { errorMessage, fetchSettings, updateSettings } from '../../api/client'
import { Field, Notice, Panel, Select } from '../primitives'

const CHOICES = [
  { hours: 0, label: 'Off' },
  { hours: 1, label: 'Every hour' },
  { hours: 6, label: 'Every 6 hours' },
  { hours: 24, label: 'Every day' },
  { hours: 168, label: 'Every week' },
]

/** How often clusters are compared with their Helm releases in the background.
    It saves on change, because it is one choice and not a form. */
export function HelmDriftSchedulePanel() {
  const [hours, setHours] = useState<number | null>(null)
  const [busy, setBusy] = useState(false)
  const [error, setError] = useState<string | null>(null)

  const load = useCallback(async () => {
    try {
      setHours((await fetchSettings()).effective.helm_drift_check_hours ?? 0)
    } catch (err) {
      setError(errorMessage(err, 'Could not load the settings.'))
    }
  }, [])
  useEffect(() => {
    void load()
  }, [load])

  async function save(next: number) {
    setBusy(true)
    setError(null)
    try {
      setHours((await updateSettings({ helm_drift_check_hours: next })).effective.helm_drift_check_hours)
    } catch (err) {
      setError(errorMessage(err, 'Could not save the setting.'))
    } finally {
      setBusy(false)
    }
  }

  // A value set through the API may be none of the choices, and is still shown.
  const choices = CHOICES.some((choice) => choice.hours === hours)
    ? CHOICES
    : [...CHOICES, { hours: hours ?? 0, label: `Every ${hours} hours` }]

  return (
    <Panel title="Drift check" bodyClassName="flex flex-col gap-4 p-4">
      {error ? <Notice tone="error">{error}</Notice> : null}
      {hours === null ? null : (
        <Field
          label="Compare clusters with their Helm releases"
          htmlFor="helm_drift_check_hours"
          hint="Each check reads every installed object. Each read is audited."
        >
          <Select
            id="helm_drift_check_hours"
            className="w-full sm:w-60"
            value={hours}
            disabled={busy}
            onChange={(event) => void save(Number(event.target.value))}
          >
            {choices.map((choice) => (
              <option key={choice.hours} value={choice.hours}>
                {choice.label}
              </option>
            ))}
          </Select>
        </Field>
      )}
    </Panel>
  )
}
