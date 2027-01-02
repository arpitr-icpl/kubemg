import { HelmDriftSchedulePanel } from '../../components/settings/HelmDriftSchedulePanel'
import { HelmRepositoriesPanel } from '../../components/settings/HelmRepositoriesPanel'
import { SettingsLayout } from '../../components/settings/SettingsLayout'

/** HelmSettings owns where a chart may be installed from, and how often clusters
    are checked for drift — server-wide, not per-cluster. */
export function HelmSettings() {
  return (
    <SettingsLayout
      title="Helm"
    >
      <div className="flex min-w-0 flex-col gap-4">
        <HelmRepositoriesPanel />
        <HelmDriftSchedulePanel />
      </div>
    </SettingsLayout>
  )
}
